package pathconfine

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveRejectsExtendedSecretNames(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{
		"credentials.json", "sub/service-account.json", "sub/Service_Account.json", "secrets.yaml",
		"vault.kdbx", "state/terraform.tfstate.backup", "site.htpasswd",
		"_netrc", "token-prod.json", "client.ovpn", "ok.md",
	} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Resolve(root, path)
		if rel == "ok.md" {
			if err != nil {
				t.Errorf("Resolve(%q) err = %v, want nil", rel, err)
			}
			continue
		}
		if !errors.Is(err, ErrSensitivePath) {
			t.Errorf("Resolve(%q) err = %v, want ErrSensitivePath", rel, err)
		}
	}
}
