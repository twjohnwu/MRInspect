package intake

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// secretNames are file names that a checkout can plant to reach the prompt.
var secretNames = []string{
	"credentials.json", "Credentials.JSON", "credentials", "credentials.csv",
	"service-account.json", "my-service-account-key.json", "service_account.json", "prod_service_account.json",
	"secrets.yaml", "secret.txt", "SECRET_KEY",
	"server.key", "cert.p12", "cert.pfx", "app.jks", "app.keystore", "vault.kdbx",
	"id_rsa", "id_rsa.pub", "id_dsa", "id_ecdsa", "id_ed25519",
	"prod.tfvars", "terraform.tfstate", "terraform.tfstate.backup",
	"kubeconfig", ".htpasswd", "site.htpasswd", "htpasswd",
	"my.netrc", "_netrc", ".netrc",
	"token.json", "token-prod.json", "tokens.json",
	"client.ovpn", "CLIENT.OVPN",
}

func TestDenylist_ExtendedSecretNames(t *testing.T) {
	t.Parallel()
	for _, name := range secretNames {
		if !IsDenylisted(name) {
			t.Errorf("IsDenylisted(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"README.md", "guide.md", "token.md", "design.md", "accounts.md"} {
		if IsDenylisted(name) {
			t.Errorf("IsDenylisted(%q) = true, want false", name)
		}
	}
}

// A directory set with a permissive include must still skip the secret names.
func TestWalk_PermissiveIncludeSkipsExtendedSecretNames(t *testing.T) {
	root := t.TempDir()
	for _, name := range secretNames {
		if err := os.WriteFile(filepath.Join(root, strings.ToLower(name)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# doc"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := walkWithTimeout(t, WalkOptions{Paths: []string{root}, Include: []string{"**/*"}})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if len(result.Files) != 1 || filepath.Base(result.Files[0]) != "README.md" {
		t.Errorf("Files = %v, want only README.md", result.Files)
	}
}
