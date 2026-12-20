package project

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mrinspect/internal/config"
)

const rootSentinel = "SENTINEL-OUTSIDE-PROJECTS-ROOT"

// writeProjectsTree lays out a registry, a system, a shared doc and a system
// doc, every one holding rootSentinel, under dir.
func writeProjectsTree(t *testing.T, dir string) {
	t.Helper()
	for _, sub := range []string{"_shared", "sys"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	writeConfineFile(t, filepath.Join(dir, "registry.yaml"), "defaultSystem: sys\n")
	writeConfineFile(t, filepath.Join(dir, "sys", "system.yaml"), "name: "+rootSentinel+"\n")
	writeConfineFile(t, filepath.Join(dir, "_shared", "guide.md"), rootSentinel)
	writeConfineFile(t, filepath.Join(dir, "sys", "notes.md"), rootSentinel)
}

// chdirRepo creates <tmp>/repo as the working directory and returns <tmp>.
func chdirRepo(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	t.Chdir(repo)
	return tmp
}

func defaultProjectsLoader() *Loader {
	dir := "./projects"
	return NewLoaderInRoot(config.ProjectsConfig{
		Directory:    dir,
		RegistryFile: dir + "/registry.yaml",
		SharedDir:    dir + "/_shared",
	}, ".")
}

func assertNothingLoaded(t *testing.T, l *Loader) {
	t.Helper()
	if l.IsAvailable() {
		t.Error("IsAvailable() = true for a projects directory outside the root")
	}
	p, err := l.LoadProfile("svc", "backend")
	if err == nil {
		t.Error("LoadProfile succeeded for a projects directory outside the root")
	}
	if p.System.Name == rootSentinel {
		t.Error("system.yaml from outside the root was loaded")
	}
	for _, doc := range append(append([]DocFile{}, p.SharedDocContents...), p.SystemDocContents...) {
		if strings.Contains(doc.Content, rootSentinel) {
			t.Errorf("outside doc %q was loaded", doc.Filename)
		}
	}
}

func TestProjectsSymlinkOutsideRootLoadsNothing(t *testing.T) {
	for name, target := range map[string]func(tmp string) string{
		"absolute outside dir": func(tmp string) string { return filepath.Join(tmp, "outside", "projects") },
		"relative ../outside":  func(string) string { return filepath.Join("..", "outside", "projects") },
	} {
		t.Run(name, func(t *testing.T) {
			tmp := chdirRepo(t)
			writeProjectsTree(t, filepath.Join(tmp, "outside", "projects"))
			symlinkOrSkip(t, target(tmp), "projects")
			assertNothingLoaded(t, defaultProjectsLoader())
		})
	}
}

func TestProjectsDirInsideRootStillLoads(t *testing.T) {
	t.Run("plain directory", func(t *testing.T) {
		chdirRepo(t)
		writeProjectsTree(t, "projects")
		p, err := defaultProjectsLoader().LoadProfile("svc", "backend")
		if err != nil {
			t.Fatalf("LoadProfile: %v", err)
		}
		if p.System.Name != rootSentinel || len(p.SharedDocContents) != 1 || len(p.SystemDocContents) != 1 {
			t.Errorf("in-root projects not fully loaded: %+v", p)
		}
	})
	t.Run("symlink to another directory inside root", func(t *testing.T) {
		chdirRepo(t)
		writeProjectsTree(t, filepath.Join("real", "projects"))
		symlinkOrSkip(t, filepath.Join("real", "projects"), "projects")
		p, err := defaultProjectsLoader().LoadProfile("svc", "backend")
		if err != nil {
			t.Fatalf("LoadProfile: %v", err)
		}
		if p.System.Name != rootSentinel {
			t.Errorf("in-root symlinked projects not loaded: %+v", p)
		}
	})
}

// An explicitly configured absolute projects directory is the operator's
// choice: it is its own trusted root, even outside the working directory and
// even when it is a symlink.
func TestAbsoluteProjectsDirIsTrustedRoot(t *testing.T) {
	tmp := chdirRepo(t)
	real := filepath.Join(tmp, "operator", "projects")
	writeProjectsTree(t, real)
	link := filepath.Join(tmp, "operator-link")
	symlinkOrSkip(t, real, link)
	l := NewLoaderInRoot(config.ProjectsConfig{
		Directory:    link,
		RegistryFile: filepath.Join(link, "registry.yaml"),
		SharedDir:    filepath.Join(link, "_shared"),
	}, ".")
	if !l.IsAvailable() {
		t.Fatal("IsAvailable() = false for an operator-configured absolute directory")
	}
	p, err := l.LoadProfile("svc", "backend")
	if err != nil {
		t.Fatalf("LoadProfile: %v", err)
	}
	if p.System.Name != rootSentinel {
		t.Errorf("operator-configured directory not loaded: %+v", p)
	}
}

func TestHiddenProjectDocsAreNotLoaded(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	chdirRepo(t)
	writeProjectsTree(t, "projects")
	writeConfineFile(t, filepath.Join("projects", "sys", ".private.md"), "HIDDEN-DOC")
	p, err := defaultProjectsLoader().LoadProfile("svc", "backend")
	if err != nil {
		t.Fatalf("LoadProfile: %v", err)
	}
	for _, doc := range p.SystemDocContents {
		if strings.Contains(doc.Content, "HIDDEN-DOC") {
			t.Errorf("hidden doc %q was loaded", doc.Filename)
		}
	}
	if !strings.Contains(logged.String(), "skipped project doc") || strings.Contains(logged.String(), ".private") {
		t.Errorf("want a skip warning naming only the configured directory, got %q", logged.String())
	}
}
