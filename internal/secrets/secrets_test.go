package secrets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMultilineDoubleQuoted(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "secrets")
	body := "A=one\nPEM=\"-----BEGIN KEY-----\nline2\n-----END KEY-----\"\nB=two\n"
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(file, "")
	if err != nil {
		t.Fatal(err)
	}
	vals := s.Map()
	pem := vals["PEM"]
	if !strings.Contains(pem, "-----BEGIN KEY-----") || !strings.Contains(pem, "line2") || !strings.Contains(pem, "-----END KEY-----") {
		t.Fatalf("pem not parsed as multiline, len=%d", len(pem))
	}
	if v := vals["B"]; v != "two" {
		t.Fatalf("trailing key %q", v)
	}
}

func TestLoadAndExpand(t *testing.T) {
	dir := t.TempDir()
	common := filepath.Join(dir, "secrets-common")
	file := filepath.Join(dir, "secrets")
	if err := os.WriteFile(common, []byte("SHARED=one\nOVER=common\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("OVER=specific\nDB=$SHARED-db\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(filepath.Join(dir, "secrets"), "")
	if err != nil {
		t.Fatal(err)
	}
	vals := s.Map()
	if v := vals["OVER"]; v != "specific" {
		t.Fatalf("override %q", v)
	}
	if v := vals["DB"]; v != "one-db" {
		t.Fatalf("expand %q", v)
	}
}

func TestSingleQuotedValuesAreLiteral(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "secrets")
	if err := os.WriteFile(file, []byte("HOME_COPY='$HOME'\nCOMMAND='$(printf unsafe)'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(file, "")
	if err != nil {
		t.Fatal(err)
	}
	vals := s.Map()
	if v := vals["HOME_COPY"]; v != "$HOME" {
		t.Fatalf("single-quoted variable expanded to %q", v)
	}
	if v := vals["COMMAND"]; v != "$(printf unsafe)" {
		t.Fatalf("single-quoted command expanded to %q", v)
	}
}
