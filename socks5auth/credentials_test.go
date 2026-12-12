package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBuiltinCredentialsAreShortAndOrdered(t *testing.T) {
	creds, err := loadCredentials("", 6)
	if err != nil {
		t.Fatalf("loadCredentials: %v", err)
	}
	if len(creds) != 6 {
		t.Fatalf("builtin credentials = %d, want 6", len(creds))
	}
	if creds[0] != (Credential{User: "admin", Pass: "admin"}) {
		t.Fatalf("first builtin credential = %+v", creds[0])
	}

	short, err := loadCredentials("", 2)
	if err != nil {
		t.Fatalf("loadCredentials(max=2): %v", err)
	}
	if len(short) != 2 {
		t.Fatalf("capped builtin credentials = %d, want 2", len(short))
	}
}

func TestLoadCredentialsPreservesOrderAndDeduplicates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creds.txt")
	content := "# spray order\nadmin:admin\n\nroot:root\nadmin:admin\nonlyuser\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	creds, err := loadCredentials(path, 10)
	if err != nil {
		t.Fatalf("loadCredentials: %v", err)
	}
	want := []Credential{
		{User: "admin", Pass: "admin"},
		{User: "root", Pass: "root"},
		{User: "onlyuser", Pass: ""},
	}
	if len(creds) != len(want) {
		t.Fatalf("credentials = %+v, want %+v", creds, want)
	}
	for i := range want {
		if creds[i] != want[i] {
			t.Fatalf("credential[%d] = %+v, want %+v", i, creds[i], want[i])
		}
	}
}

func TestLoadCredentialsRespectsCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creds.txt")
	if err := os.WriteFile(path, []byte("a:a\nb:b\nc:c\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	creds, err := loadCredentials(path, 2)
	if err != nil {
		t.Fatalf("loadCredentials: %v", err)
	}
	if len(creds) != 2 || creds[0].User != "a" || creds[1].User != "b" {
		t.Fatalf("credentials = %+v", creds)
	}
}

func TestLoadCredentialsRejectsEmptyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creds.txt")
	if err := os.WriteFile(path, []byte("# only comments\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCredentials(path, 6); err == nil {
		t.Fatal("expected an error for a file without usable entries")
	}
	if _, err := loadCredentials("", 0); err == nil {
		t.Fatal("expected an error for max=0")
	}
	if _, err := loadCredentials(filepath.Join(t.TempDir(), "missing"), 6); err == nil {
		t.Fatal("expected an error for a missing file")
	}
}
