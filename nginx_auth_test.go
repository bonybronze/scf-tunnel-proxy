package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestIndependentCredentialsAndNginxHashSave(t *testing.T) {
	if _, err := exec.LookPath("htpasswd"); err != nil {
		t.Skip("htpasswd is not installed")
	}
	_, a := setupTest(t)
	defer a.shutdown()
	settings := editableSettings(a)
	settings.User = "console-user"
	settings.Password = "console-secret"
	settings.SOCKS5User = "socks-user"
	settings.SOCKS5Password = "socks-secret"
	settings.Nginx.User = "gateway-user"
	settings.Nginx.Password = "gateway-secret"
	if err := a.saveSettings(settings); err != nil {
		t.Fatal(err)
	}
	config := a.config()
	if config.User != "console-user" || config.Password != "console-secret" || config.SOCKS5User != "socks-user" || config.SOCKS5Password != "socks-secret" || config.Nginx.User != "gateway-user" {
		t.Fatalf("independent credentials were not applied: %+v", config)
	}
	rawSettings, err := os.ReadFile(config.settingsPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawSettings), "gateway-secret") {
		t.Fatal("Nginx plaintext password was written to settings.json")
	}
	htpasswd, err := os.ReadFile(config.nginxAuthPath())
	if err != nil {
		t.Fatal(err)
	}
	entry := string(htpasswd)
	if !strings.HasPrefix(entry, "gateway-user:$2") || strings.Contains(entry, "gateway-secret") {
		t.Fatalf("invalid bcrypt gateway entry: %s", entry)
	}
	info, err := os.Stat(config.nginxAuthPath())
	if err != nil || info.Mode().Perm() != 0640 {
		t.Fatalf("Nginx credential mode = %v %v", info, err)
	}
}

func TestNginxRenamePreservesHashAndRollback(t *testing.T) {
	_, a := setupTest(t)
	defer a.shutdown()
	path := a.config().nginxAuthPath()
	original := []byte("admin:$2y$05$abcdefghijklmnopqrstuvwxyzabcdefghijklmnopqrstuvwxyzabcd\n")
	if err := writeAtomicSecretFile(path, original, 0640); err != nil {
		t.Fatal(err)
	}
	settings := editableSettings(a)
	settings.Nginx.User = "renamed"
	changed, rollback, err := prepareNginxUpdate(a.config(), settings)
	if err != nil || !changed {
		t.Fatalf("rename update = %t %v", changed, err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(raw), "renamed:$2y$") {
		t.Fatalf("hash was not preserved on rename: %s", raw)
	}
	rollback()
	raw, _ = os.ReadFile(path)
	if string(raw) != string(original) {
		t.Fatal("rollback did not restore the original credential")
	}
}
