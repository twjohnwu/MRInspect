package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mrinspect/internal/config"
)

const confineSentinel = "SENTINEL-OUTSIDE-ROOT-CONTENT"

type confineFixture struct {
	root    string
	outside string
	loader  *Loader
}

// newConfineFixture lays out <tmp>/projects (the configured root) next to
// <tmp>/outside, which holds a system.yaml and a .md carrying the sentinel.
func newConfineFixture(t *testing.T, registry string) confineFixture {
	t.Helper()
	tmp := t.TempDir()
	root := filepath.Join(tmp, "projects")
	outside := filepath.Join(tmp, "outside")
	for _, dir := range []string{filepath.Join(root, "_shared"), filepath.Join(root, "sys"), outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	writeConfineFile(t, filepath.Join(root, "registry.yaml"), registry)
	writeConfineFile(t, filepath.Join(root, "sys", "system.yaml"), "name: Inside\n")
	writeConfineFile(t, filepath.Join(outside, "system.yaml"), "name: Outside\n")
	writeConfineFile(t, filepath.Join(outside, "secret.md"), confineSentinel)
	return confineFixture{
		root:    root,
		outside: outside,
		loader: NewLoader(config.ProjectsConfig{
			Directory:    root,
			RegistryFile: filepath.Join(root, "registry.yaml"),
			SharedDir:    filepath.Join(root, "_shared"),
		}),
	}
}

func writeConfineFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
}

func assertNoSentinel(t *testing.T, p LoadedProject) {
	t.Helper()
	for _, doc := range append(append([]DocFile{}, p.SharedDocContents...), p.SystemDocContents...) {
		if strings.Contains(doc.Content, confineSentinel) {
			t.Errorf("outside content leaked through %q", doc.Filename)
		}
	}
}

func TestLoadProfileRejectsEscapingSystemName(t *testing.T) {
	for name, system := range map[string]string{
		"parent traversal": "../outside",
		"absolute":         "ABSOLUTE",
		"dot":              ".",
	} {
		t.Run(name, func(t *testing.T) {
			f := newConfineFixture(t, "")
			if system == "ABSOLUTE" {
				system = f.outside
			}
			writeConfineFile(t, filepath.Join(f.root, "registry.yaml"), "defaultSystem: \""+system+"\"\n")
			p, err := f.loader.LoadProfile("svc", "backend")
			if err == nil {
				t.Errorf("LoadProfile accepted system name %q (loaded %q)", system, p.System.Name)
			}
			assertNoSentinel(t, p)
		})
	}
}

func TestLoadProfileSymlinkedMarkdown(t *testing.T) {
	f := newConfineFixture(t, "defaultSystem: sys\n")
	writeConfineFile(t, filepath.Join(f.root, "sys", "real.md"), "inside real")
	symlinkOrSkip(t, filepath.Join(f.outside, "secret.md"), filepath.Join(f.root, "sys", "escape.md"))
	symlinkOrSkip(t, filepath.Join(f.root, "sys", "real.md"), filepath.Join(f.root, "sys", "alias.md"))
	symlinkOrSkip(t, filepath.Join(f.outside, "secret.md"), filepath.Join(f.root, "_shared", "escape-shared.md"))

	p, err := f.loader.LoadProfile("svc", "backend")
	if err != nil {
		t.Fatalf("LoadProfile: %v", err)
	}
	assertNoSentinel(t, p)
	names := map[string]string{}
	for _, doc := range p.SystemDocContents {
		names[doc.Filename] = doc.Content
	}
	if names["alias.md"] != "inside real" || names["real.md"] != "inside real" {
		t.Errorf("inside-root symlink must still load, got %v", names)
	}
	if _, ok := names["escape.md"]; ok {
		t.Errorf("escaping symlink was loaded")
	}
}

func TestLoadProfileSymlinkedDirectories(t *testing.T) {
	for name, link := range map[string]func(f confineFixture) string{
		"shared dir":       func(f confineFixture) string { return filepath.Join(f.root, "_shared") },
		"service-type dir": func(f confineFixture) string { return filepath.Join(f.root, "_shared", "backend") },
		"system dir":       func(f confineFixture) string { return filepath.Join(f.root, "sys") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newConfineFixture(t, "defaultSystem: sys\n")
			path := link(f)
			if err := os.RemoveAll(path); err != nil {
				t.Fatalf("remove %s: %v", path, err)
			}
			symlinkOrSkip(t, f.outside, path)
			// system.yaml lives in sys; keep it loadable so docs are reached.
			if path != filepath.Join(f.root, "sys") {
				writeConfineFile(t, filepath.Join(f.root, "sys", "system.yaml"), "name: Inside\n")
			} else {
				writeConfineFile(t, filepath.Join(f.outside, "system.yaml"), "name: Outside\n")
			}
			p, err := f.loader.LoadProfile("svc", "backend")
			if err != nil {
				t.Logf("LoadProfile: %v", err)
			}
			assertNoSentinel(t, p)
		})
	}
}

func TestLoadProfileRejectsSymlinkedRegistry(t *testing.T) {
	f := newConfineFixture(t, "")
	writeConfineFile(t, filepath.Join(f.outside, "registry.yaml"), "defaultSystem: sys\n")
	registry := filepath.Join(f.root, "registry.yaml")
	if err := os.Remove(registry); err != nil {
		t.Fatalf("remove: %v", err)
	}
	symlinkOrSkip(t, filepath.Join(f.outside, "registry.yaml"), registry)
	if p, err := f.loader.LoadProfile("svc", "backend"); err == nil {
		t.Errorf("LoadProfile read a registry symlinked outside the root (system %q)", p.SystemDirectory)
	}
}
