package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	_ "modernc.org/sqlite"

	"noteclaw/internal/vault"
)

// Default and maximum page sizes for the SQLite viewer. The limits are
// deliberately small: a page is rendered in the browser and Tabulator does not
// need more than a few hundred rows at a time.
const (
	sqliteDefaultPageSize = 50
	sqliteMaxPageSize     = 1000
)

type sqliteColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
	// PrimaryKey marks the column as part of the primary key. It is not sent to
	// the browser; the server only needs it to detect INTEGER PRIMARY KEY edits,
	// which also change the hidden rowid used to locate the row.
	PrimaryKey bool `json:"-"`
}

type sqliteTable struct {
	Name    string         `json:"name"`
	Type    string         `json:"type"` // "table" or "view"
	Columns []sqliteColumn `json:"columns"`
	// Editable is true when rows can be updated in place. Views and WITHOUT
	// ROWID tables have no stable rowid, so the viewer keeps them read-only.
	Editable bool `json:"editable"`
}

// openSQLiteReadOnly opens a vault database without ever creating or writing
// it. The media path is validated by MediaFile, so only files inside the vault
// with a known database extension reach this point.
func (s *Server) openSQLiteReadOnly(mediaPath string) (*sql.DB, error) {
	return s.openSQLite(mediaPath, true)
}

// openSQLite opens a vault database. Editing uses mode=rw (never rwcreate) so a
// missing file is reported instead of being created. Read-only mode additionally
// asks SQLite to reject any write.
func (s *Server) openSQLite(mediaPath string, readOnly bool) (*sql.DB, error) {
	abs, ok := s.vault.MediaFile(mediaPath)
	if !ok {
		return nil, errSQLiteNotFound
	}
	if vault.MediaType(mediaPath) != "database" {
		return nil, errSQLiteNotDatabase
	}
	// percent-encode the path so spaces/accents survive the file: URI. A busy
	// timeout lets the viewer and an in-flight edit share the database without
	// failing immediately on SQLITE_BUSY.
	u := url.URL{Scheme: "file", Path: abs}
	params := url.Values{}
	params.Set("_pragma", "busy_timeout(5000)")
	if readOnly {
		params.Set("mode", "ro")
		params.Add("_pragma", "query_only(1)")
	} else {
		params.Set("mode", "rw")
	}
	dsn := u.String() + "?" + params.Encode()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

var (
	errSQLiteNotFound    = fmt.Errorf("database file not found")
	errSQLiteNotDatabase = fmt.Errorf("not a database file")
)

// quoteIdent quotes a SQLite identifier. Table and column names come from
// sqlite_master/PRAGMA before they are used, and are never taken from raw
// client input without validation.
func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// handleSQLiteTables lists tables and views with their columns.
func (s *Server) handleSQLiteTables(w http.ResponseWriter, r *http.Request) {
	mediaPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if mediaPath == "" {
		writeError(w, http.StatusBadRequest, "Missing path")
		return
	}

	db, err := s.openSQLiteReadOnly(mediaPath)
	if err != nil {
		writeSQLiteOpenError(w, err)
		return
	}
	defer db.Close()

	rows, err := db.QueryContext(r.Context(),
		`SELECT name, type FROM sqlite_master
		 WHERE type IN ('table','view') AND name NOT LIKE 'sqlite\_%' ESCAPE '\'
		 ORDER BY type, name`)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Could not read database schema")
		return
	}
	defer rows.Close()

	tables := []sqliteTable{}
	for rows.Next() {
		var t sqliteTable
		if err := rows.Scan(&t.Name, &t.Type); err != nil {
			writeError(w, http.StatusInternalServerError, "Could not read database schema")
			return
		}
		tables = append(tables, t)
	}
	if err := rows.Err(); err != nil {
		writeError(w, http.StatusBadRequest, "Could not read database schema")
		return
	}
	// Finish the sqlite_master result before reading PRAGMA on the same
	// connection; with one connection open, nesting the queries deadlocks.
	rows.Close()

	for i := range tables {
		cols, err := tableColumns(r, db, tables[i].Name)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Could not read table columns")
			return
		}
		tables[i].Columns = cols
		_, tables[i].Editable = editableRowID(r.Context(), db, tables[i].Name, tables[i].Type, cols)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"path":   mediaPath,
		"tables": tables,
	})
}

func tableColumns(r *http.Request, db *sql.DB, table string) ([]sqliteColumn, error) {
	rows, err := db.QueryContext(r.Context(), "PRAGMA table_info("+quoteIdent(table)+")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cols := []sqliteColumn{}
	for rows.Next() {
		var (
			cid       int
			name      string
			colType   sql.NullString
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, sqliteColumn{
			Name:       name,
			Type:       strings.ToUpper(colType.String),
			PrimaryKey: pk > 0,
		})
	}
	return cols, rows.Err()
}

// rowidAliases are the three names SQLite accepts for the hidden row identifier.
// A declared column with the same name shadows the alias, so the first name not
// used by the table is chosen.
var rowidAliases = []string{"rowid", "_rowid_", "oid"}

func rowIDAlias(cols []sqliteColumn) (string, bool) {
	for _, alias := range rowidAliases {
		shadowed := false
		for _, col := range cols {
			if strings.EqualFold(col.Name, alias) {
				shadowed = true
				break
			}
		}
		if !shadowed {
			return alias, true
		}
	}
	return "", false
}

// tableHasRowID probes the alias. The alias is unquoted on purpose: quoting an
// unknown name makes SQLite fall back to a double-quoted string literal, which
// would wrongly succeed on WITHOUT ROWID tables. Since rowIDAlias() already
// proved the name is not a declared column, the bare name is the hidden rowid.
func tableHasRowID(ctx context.Context, db *sql.DB, table, alias string) bool {
	var probe any
	err := db.QueryRowContext(ctx,
		"SELECT "+alias+" FROM "+quoteIdent(table)+" LIMIT 1").Scan(&probe)
	return err == nil || err == sql.ErrNoRows
}

// editableRowID returns the rowid alias to use for updates, when the table
// supports it.
func editableRowID(ctx context.Context, db *sql.DB, table, kind string, cols []sqliteColumn) (string, bool) {
	if kind != "table" {
		return "", false
	}
	alias, ok := rowIDAlias(cols)
	if !ok || !tableHasRowID(ctx, db, table, alias) {
		return "", false
	}
	return alias, true
}

// lookupTableKind tells whether the name is a table or a view.
func lookupTableKind(ctx context.Context, db *sql.DB, table string) (string, error) {
	var kind string
	err := db.QueryRowContext(ctx,
		`SELECT type FROM sqlite_master
		 WHERE type IN ('table','view') AND name = ? LIMIT 1`, table).Scan(&kind)
	return kind, err
}

// handleSQLiteRows returns one page of a table. The response shape matches what
// Tabulator expects for remote pagination: {data, last_page}. Sorting is limited
// to real columns of the requested table, so it cannot be used for injection.
func (s *Server) handleSQLiteRows(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	mediaPath := strings.TrimSpace(q.Get("path"))
	table := strings.TrimSpace(q.Get("table"))
	if mediaPath == "" || table == "" {
		writeError(w, http.StatusBadRequest, "Missing path or table")
		return
	}

	page := parseIntDefault(q.Get("page"), 1)
	if page < 1 {
		page = 1
	}
	size := parseIntDefault(q.Get("size"), sqliteDefaultPageSize)
	if size < 1 {
		size = sqliteDefaultPageSize
	}
	if size > sqliteMaxPageSize {
		size = sqliteMaxPageSize
	}

	db, err := s.openSQLiteReadOnly(mediaPath)
	if err != nil {
		writeSQLiteOpenError(w, err)
		return
	}
	defer db.Close()

	cols, ok, err := lookupTableColumns(r, db, table)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Could not read table")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "Table not found")
		return
	}
	kind, err := lookupTableKind(r.Context(), db, table)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Could not read table")
		return
	}
	ridAlias, editable := editableRowID(r.Context(), db, table, kind, cols)

	orderBy := ""
	if sortParam := strings.TrimSpace(q.Get("sort")); sortParam != "" {
		if name, found := matchColumn(cols, sortParam); found {
			dir := "ASC"
			if strings.EqualFold(q.Get("dir"), "desc") {
				dir = "DESC"
			}
			orderBy = " ORDER BY " + quoteIdent(name) + " " + dir
		}
	}

	var total int64
	if err := db.QueryRowContext(r.Context(),
		"SELECT COUNT(*) FROM "+quoteIdent(table)).Scan(&total); err != nil {
		writeError(w, http.StatusBadRequest, "Could not count table rows")
		return
	}

	// Carry the hidden rowid alongside the visible columns so the browser can
	// update exactly one row. __rowid__ is only present for editable tables.
	selectList := "*"
	if editable {
		selectList = ridAlias + " AS __rowid__, *"
	}

	offset := int64(page-1) * int64(size)
	query := "SELECT " + selectList + " FROM " + quoteIdent(table) + orderBy + " LIMIT ? OFFSET ?"
	rows, err := db.QueryContext(r.Context(), query, size, offset)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Could not read table rows")
		return
	}
	defer rows.Close()

	fields, err := rows.Columns()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Could not read table rows")
		return
	}
	columnOffset := 0
	if editable {
		columnOffset = 1
	}
	data := []map[string]any{}
	for rows.Next() {
		values := make([]any, len(fields))
		ptrs := make([]any, len(fields))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			writeError(w, http.StatusInternalServerError, "Could not read table rows")
			return
		}
		row := make(map[string]any, len(fields))
		if editable && len(values) > 0 {
			row["__rowid__"] = fmt.Sprint(values[0])
		}
		for i, v := range values[columnOffset:] {
			row["c"+strconv.Itoa(i)] = sqliteValue(v)
		}
		data = append(data, row)
	}
	if err := rows.Err(); err != nil {
		writeError(w, http.StatusBadRequest, "Could not read table rows")
		return
	}

	lastPage := int(math.Ceil(float64(total) / float64(size)))
	if lastPage < 1 {
		lastPage = 1
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data":      data,
		"last_page": lastPage,
		"total":     total,
		"page":      page,
		"size":      size,
		"editable":  editable,
	})
}

// handleSQLiteUpdateCell updates a single cell, addressing the row by its hidden
// rowid. Table, column and rowid are validated against the live schema, so the
// statement never interpolates client-provided identifiers.
func (s *Server) handleSQLiteUpdateCell(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		Path   string  `json:"path"`
		Table  string  `json:"table"`
		Column string  `json:"column"`
		RowID  string  `json:"rowid"`
		Value  *string `json:"value"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&payload); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if strings.TrimSpace(payload.Path) == "" || strings.TrimSpace(payload.Table) == "" ||
		strings.TrimSpace(payload.Column) == "" {
		writeError(w, http.StatusBadRequest, "Missing path, table or column")
		return
	}
	rowID, err := strconv.ParseInt(strings.TrimSpace(payload.RowID), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid row id")
		return
	}

	db, err := s.openSQLite(payload.Path, false)
	if err != nil {
		writeSQLiteOpenError(w, err)
		return
	}
	defer db.Close()

	kind, err := lookupTableKind(r.Context(), db, payload.Table)
	if err == sql.ErrNoRows {
		writeError(w, http.StatusNotFound, "Table not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "Could not read table")
		return
	}
	if kind != "table" {
		writeError(w, http.StatusBadRequest, "Views are read-only")
		return
	}
	cols, ok, err := lookupTableColumns(r, db, payload.Table)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Could not read table")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "Table not found")
		return
	}
	columnName, found := matchColumn(cols, payload.Column)
	if !found {
		writeError(w, http.StatusBadRequest, "Column not found")
		return
	}
	ridAlias, editable := editableRowID(r.Context(), db, payload.Table, kind, cols)
	if !editable {
		writeError(w, http.StatusBadRequest, "Table does not support editing")
		return
	}

	var value any
	if payload.Value != nil {
		// SQLite applies the column affinity to the bound text, so numeric
		// columns still store numbers without any client-side coercion.
		value = *payload.Value
	}
	result, err := db.ExecContext(r.Context(),
		"UPDATE "+quoteIdent(payload.Table)+
			" SET "+quoteIdent(columnName)+" = ?"+
			" WHERE "+ridAlias+" = ?",
		value, rowID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Could not update row: "+err.Error())
		return
	}
	if affected, err := result.RowsAffected(); err == nil && affected == 0 {
		writeError(w, http.StatusNotFound, "Row not found")
		return
	}

	// Editing an INTEGER PRIMARY KEY also changes the hidden rowid. Report the
	// new one so the viewer can keep addressing the same row without a reload.
	newRowID := strconv.FormatInt(rowID, 10)
	if changesRowID(columnName, cols) {
		var actual int64
		if err := db.QueryRowContext(r.Context(),
			"SELECT "+ridAlias+" FROM "+quoteIdent(payload.Table)+
				" WHERE "+quoteIdent(columnName)+" = ? LIMIT 1", value).Scan(&actual); err == nil {
			newRowID = strconv.FormatInt(actual, 10)
		}
	}

	s.vault.Invalidate()
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "rowid": newRowID})
}

// changesRowID reports whether updating this column can change the rowid. Only
// an INTEGER PRIMARY KEY aliases the rowid; a TEXT PRIMARY KEY does not.
func changesRowID(column string, cols []sqliteColumn) bool {
	for _, col := range cols {
		if strings.EqualFold(col.Name, column) {
			return col.PrimaryKey && strings.EqualFold(strings.TrimSpace(col.Type), "INTEGER")
		}
	}
	return false
}

func lookupTableColumns(r *http.Request, db *sql.DB, table string) ([]sqliteColumn, bool, error) {
	var name string
	err := db.QueryRowContext(r.Context(),
		`SELECT name FROM sqlite_master
		 WHERE type IN ('table','view') AND name = ? LIMIT 1`, table).Scan(&name)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	cols, err := tableColumns(r, db, name)
	if err != nil {
		return nil, false, err
	}
	return cols, true, nil
}

func matchColumn(cols []sqliteColumn, name string) (string, bool) {
	for _, c := range cols {
		if strings.EqualFold(c.Name, name) {
			return c.Name, true
		}
	}
	return "", false
}

// sqliteValue converts a driver value into something JSON-safe. BLOBs are large
// and binary, so they are summarised instead of being sent to the browser.
func sqliteValue(v any) any {
	switch value := v.(type) {
	case nil:
		return nil
	case []byte:
		if utf8.Valid(value) {
			return string(value)
		}
		return fmt.Sprintf("[BLOB %d bytes]", len(value))
	case int64, float64, bool, string:
		return value
	default:
		return fmt.Sprint(value)
	}
}

func parseIntDefault(raw string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return fallback
	}
	return n
}

func writeSQLiteOpenError(w http.ResponseWriter, err error) {
	switch err {
	case errSQLiteNotFound:
		writeError(w, http.StatusNotFound, "Database file not found")
	case errSQLiteNotDatabase:
		writeError(w, http.StatusBadRequest, "Not a SQLite database file")
	default:
		writeError(w, http.StatusBadRequest, "Could not open database: "+err.Error())
	}
}
