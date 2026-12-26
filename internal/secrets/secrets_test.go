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

func TestCRLFParsing(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "secrets")
	body := "\r\nA=one\r\nB=\"two\"\r\nC='three'\r\nEMPTY=\r\n"
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(file, "")
	if err != nil {
		t.Fatal(err)
	}
	vals := s.Map()
	for k, want := range map[string]string{"A": "one", "B": "two", "C": "three", "EMPTY": ""} {
		if got := vals[k]; got != want {
			t.Fatalf("%s = %q, want %q", k, got, want)
		}
	}
}

func TestExpandErrorReportsEntryLine(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "secrets")
	if err := os.WriteFile(file, []byte("OK=1\nBAD=${UNTERMINATED\nNEXT=2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(file, "")
	if err == nil || !strings.Contains(err.Error(), "line 2:") {
		t.Fatalf("got %v, want line 2 error", err)
	}
}

func TestVariableNamesAreASCII(t *testing.T) {
	got := map[string]string{}
	if err := parse("A=x\nB=\"pa$ærlig-$A\"\n", got); err != nil {
		t.Fatal(err)
	}
	if got["B"] != "pa$ærlig-x" {
		t.Errorf("B=%q", got["B"])
	}
}

func TestInlineComments(t *testing.T) {
	got := map[string]string{}
	src := "EMPTY= # set in production\nSPACE=a # note\nTAB=b\t# note\nHASH=#c#d\nLAST= #"
	if err := parse(src, got); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"EMPTY": "", "SPACE": "a", "TAB": "b", "HASH": "#c#d", "LAST": ""} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
}

func TestCommandSubstitutionWithParensAndQuotes(t *testing.T) {
	got := map[string]string{}
	src := strings.Join([]string{
		`QUOTED_SINGLE=$(printf '(ok)')`,
		`QUOTED_DOUBLE=$(printf "a)b")`,
		`NESTED=$(echo $(printf hi))`,
		`NESTED_IN_QUOTES=$(echo "$(printf 'a)b')")`,
		`ESCAPED=$(printf a\)b)`,
	}, "\n") + "\n"
	if err := parse(src, got); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{
		"QUOTED_SINGLE":    "(ok)",
		"QUOTED_DOUBLE":    "a)b",
		"NESTED":           "hi",
		"NESTED_IN_QUOTES": "a)b",
		"ESCAPED":          "a)b",
	} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
	if err := parse("BAD=$(echo \"$(echo hi)\"\n", map[string]string{}); err == nil || !strings.Contains(err.Error(), "unterminated command substitution") {
		t.Errorf("unterminated nested substitution: got %v", err)
	}
}
