package envfile

import "testing"

func TestEncodeUnicode(t *testing.T) {
	got := Encode(map[string]string{"foo": `你好 means hello, "欢迎" means welcome`}, []string{"foo"})
	want := "foo=你好 means hello, \"欢迎\" means welcome\n"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestEncodeBackslash(t *testing.T) {
	got := Encode(map[string]string{"foo": `hello\nthere`}, []string{"foo"})
	if got != "foo=hello\\\\nthere\n" {
		t.Fatalf("%q", got)
	}
}
