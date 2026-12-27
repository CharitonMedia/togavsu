package identity

import "testing"

func TestCheckCredentialRejectsWeakChoices(t *testing.T) {
	if err := CheckCredential("aaaaaaaaaaaa", "ada@example.test"); err == nil {
		t.Fatal("repeated password accepted")
	}
	if err := CheckCredential("password1234", ""); err == nil {
		t.Fatal("common password accepted")
	}
	if err := CheckCredential("ada@example.testxx", "ada@example.test"); err == nil {
		t.Fatal("password containing the email accepted")
	}
	if err := CheckCredential("correct-horse-battery", "ada@example.test"); err != nil {
		t.Fatal(err)
	}
	if err := CheckCredential("short", ""); err == nil {
		t.Fatal("short password accepted")
	}
}

func TestSetupRefusesWeakPassword(t *testing.T) {
	b := newDefaultBox(t)
	in := SetupInput{
		FirmName: "North Firm", TimeZone: "America/Chicago", AdminName: "Ada Admin",
		AdminEmail: "ada@example.test", Password: "aaaaaaaaaaaa", BackupPassphrase: "backup-passphrase",
	}
	if _, err := b.svc.Setup(t.Context(), in); err == nil {
		t.Fatal("weak setup password accepted")
	}
	in.Password = "correct-horse-battery"
	if _, err := b.svc.Setup(t.Context(), in); err != nil {
		t.Fatal(err)
	}
}
