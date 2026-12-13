package vault

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMoveMediaRenamesFileAndRewritesLinks(t *testing.T) {
	root := t.TempDir()
	v, err := New(root)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	attachments := filepath.Join(root, "_attachments")
	if err := os.MkdirAll(attachments, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	oldPath := filepath.Join(attachments, "antigo.pdf")
	newPath := filepath.Join(attachments, "novo.pdf")
	if err := os.WriteFile(oldPath, []byte("%PDF-1.4"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	notePath := filepath.Join(root, "nota.md")
	note := "# Aula\n\n![[antigo.pdf]]\n\n![[antigo.pdf|PDF da aula]]\n\n[abrir](_attachments/antigo.pdf)\n"
	if err := os.WriteFile(notePath, []byte(note), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if msg := v.MoveMedia("_attachments/antigo.pdf", "_attachments/novo.pdf"); msg != "" {
		t.Fatalf("MoveMedia() = %q, want empty", msg)
	}

	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("old file still exists, stat error = %v", err)
	}
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("new file does not exist: %v", err)
	}

	data, err := os.ReadFile(notePath)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	got := string(data)
	for _, want := range []string{
		"![[novo.pdf]]",
		"![[novo.pdf|PDF da aula]]",
		"[abrir](_attachments/novo.pdf)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("note does not contain %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "antigo.pdf") {
		t.Errorf("note still contains old filename:\n%s", got)
	}
}

func TestMoveMediaToAnotherFolderKeepsLinks(t *testing.T) {
	root := t.TempDir()
	v, err := New(root)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	if err := os.MkdirAll(filepath.Join(root, "_attachments"), 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "_attachments", "aula.pdf"), []byte("%PDF-1.4"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	notePath := filepath.Join(root, "nota.md")
	if err := os.WriteFile(notePath, []byte("![[aula.pdf]]\n"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if msg := v.MoveMedia("_attachments/aula.pdf", "docs/aula.pdf"); msg != "" {
		t.Fatalf("MoveMedia() = %q, want empty", msg)
	}

	data, err := os.ReadFile(notePath)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if string(data) != "![[aula.pdf]]\n" {
		t.Fatalf("note changed unexpectedly:\n%s", data)
	}
}
