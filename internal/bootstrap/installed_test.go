package bootstrap

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstalledSecretsWithEmptyEnvironment(t *testing.T) {
	env, key := validEnv()
	for _, keyText := range []string{base64.StdEncoding.EncodeToString(key), hex.EncodeToString(key), strings.ToUpper(hex.EncodeToString(key))} {
		dir := t.TempDir()
		files := map[string]string{"database_url": env["TOGAVSU_DATABASE_URL"], "field_key": keyText, "domain": env["TOGAVSU_DOMAIN"], "supervisor_token": env["TOGAVSU_SUPERVISOR_SECRET"]}
		for file, value := range files {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(" \t"+value+"\r\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		cfg, err := LoadInstalledFrom(func(string) string { return "" }, dir)
		if err != nil || cfg.DatabaseURL != env["TOGAVSU_DATABASE_URL"] || cfg.SupervisorSecret != env["TOGAVSU_SUPERVISOR_SECRET"] || cfg.Domain != env["TOGAVSU_DOMAIN"] || !bytes.Equal(cfg.EncryptionKey, key) {
			t.Fatal("installed config", cfg.Domain, err)
		}
		got, _ := os.ReadFile(filepath.Join(dir, "field_key"))
		if string(got) != " \t"+keyText+"\r\n" {
			t.Fatal("key rewritten")
		}
		override := func(name string) string {
			if name == "TOGAVSU_DOMAIN" {
				return "other.example"
			}
			return env[name]
		}
		if _, err := LoadInstalledFrom(override, dir); err == nil {
			t.Fatal("domain mismatch accepted")
		}
		if err := os.Remove(filepath.Join(dir, "field_key")); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadInstalledFrom(func(string) string { return "" }, dir); err == nil {
			t.Fatal("missing key accepted")
		}
		if _, err := LoadInstalledFrom(func(name string) string { return env[name] }, dir); err != nil {
			t.Fatal("explicit environment must win", err)
		}
	}
}

func TestInstalledSecretsRejectInvalidValues(t *testing.T) {
	env, _ := validEnv()
	for file, invalid := range map[string]string{"database_url": "mysql://bad", "field_key": "abcd", "domain": "https://bad", "supervisor_token": "short"} {
		dir := t.TempDir()
		for name, value := range map[string]string{"database_url": env["TOGAVSU_DATABASE_URL"], "field_key": env["TOGAVSU_ENCRYPTION_KEY"], "domain": env["TOGAVSU_DOMAIN"], "supervisor_token": env["TOGAVSU_SUPERVISOR_SECRET"]} {
			if name == file {
				value = invalid
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := LoadInstalledFrom(func(string) string { return "" }, dir); err == nil {
			t.Fatal("accepted invalid", file)
		}
	}
	env["TOGAVSU_DOMAIN"] = "192.168.1.10"
	if _, err := LoadFrom(func(name string) string { return env[name] }); err != nil {
		t.Fatal("IPv4 domain", err)
	}
	// IPv6 literals are refused: absolute links built from the domain would need brackets.
	for _, host := range []string{"::1", "2001:db8::1"} {
		env["TOGAVSU_DOMAIN"] = host
		if _, err := LoadFrom(func(name string) string { return env[name] }); err == nil {
			t.Fatal("accepted IPv6 domain", host)
		}
	}
}
