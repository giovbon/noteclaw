package httpapi

import (
	"database/sql"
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

// Default and maximum page sizes for the read-only SQLite viewer. The limits
// are deliberately small: a page is rendered in the browser and Tabulator does
// not need more than a few hundred rows at a time.
const (
	sqliteDefaultPageSize = 50
	sqliteMaxPageSize     = 1000
)

type sqliteColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type sqliteTable struct {
	Name    string         `json:"name"`
	Type    string         `json:"type"` // "table" or "view"
	Columns []sqliteColumn `json:"columns"`
}

// openSQLiteReadOnly opens a vault database without ever creating or writing
// it. The media path is validated by MediaFile, so only files inside the vault
// with a known database extension reach this point.
func (s *Server) openSQLiteReadOnly(mediaPath string) (*sql.DB, error) {
	abs, ok := s.vault.MediaFile(mediaPath)
	if !ok {
		return nil, errSQLiteNotFound
	}
	if vault.MediaType(mediaPath) != "database" {
		return nil, errSQLiteNotDatabase
	}
	// percent-encode the path so spaces/accents survive the file: URI, and set
	// mode=ro so SQLite refuses to create or modify the file.
	u := url.URL{Scheme: "file", Path: abs}
	dsn := u.String() + "?mode=ro&_pragma=query_only(1)"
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
		cols = append(cols, sqliteColumn{Name: name, Type: strings.ToUpper(colType.String)})
	}
	return cols, rows.Err()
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

	offset := int64(page-1) * int64(size)
	query := "SELECT * FROM " + quoteIdent(table) + orderBy + " LIMIT ? OFFSET ?"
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
		for i, v := range values {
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
	})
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
