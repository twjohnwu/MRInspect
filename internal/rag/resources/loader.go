package resources

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
	"mrinspect/internal/pathconfine"
)

type fileRegistry struct {
	Sets []fileSet `yaml:"sets"`
}

type fileSet struct {
	Name    string   `yaml:"name"`
	Tags    []string `yaml:"tags"`
	Mode    string   `yaml:"mode"`
	Paths   []string `yaml:"paths"`
	Include []string `yaml:"include"`
	Exclude []string `yaml:"exclude"`
}

// Load reads projects/resources.yaml (canonical) under repoRoot, merges the
// per-system overlay projects/<system>/resources.yaml when system is
// non-empty, resolves all paths against repoRoot, and returns the ordered,
// merged sets (REQ-01).
func Load(repoRoot, system string) (Registry, error) {
	return LoadWithProjectsDir(repoRoot, "projects", system)
}

// LoadWithProjectsDir is Load for a configured projects directory. A relative
// projectsDir keeps the layout Load documents. An absolute one was set by the
// operator: resources.yaml is read from it, a path declared as projects/... is
// mapped onto it and confined to it, any other path is rejected, and nothing
// is read from repoRoot.
func LoadWithProjectsDir(repoRoot, projectsDir, system string) (Registry, error) {
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		return Registry{}, fmt.Errorf("Load: resolve repo root: %w", err)
	}

	if system != "" && (system == "." || !filepath.IsLocal(system)) {
		return Registry{}, fmt.Errorf("Load: system name %q must be a relative path inside the projects directory", system)
	}

	operatorDir := ""
	if filepath.IsAbs(projectsDir) {
		operatorDir = filepath.Clean(projectsDir)
		root = operatorDir
		projectsDir = operatorDir
	} else {
		relDir, nonDefault := pathconfine.RelativeProjectsDir(projectsDir)
		if err := pathconfine.CheckProjectsDir(root, relDir); err != nil {
			return Registry{}, fmt.Errorf("Load: %w", err)
		}
		projectsDir = filepath.Join(root, relDir)
		if nonDefault {
			// Still confined to root (resolveSets checks it); declarations map
			// onto the directory like an operator-set one.
			operatorDir = projectsDir
		}
	}

	canonical, found, err := loadFile(projectsDir, filepath.Join(projectsDir, "resources.yaml"))
	if err != nil {
		return Registry{}, fmt.Errorf("Load: canonical resources: %w", err)
	}
	if !found {
		return Registry{}, nil
	}

	sets := canonical
	if system != "" {
		overlay, found, err := loadFile(projectsDir, filepath.Join(projectsDir, system, "resources.yaml"))
		if err != nil {
			return Registry{}, fmt.Errorf("Load: system resources: %w", err)
		}
		if found {
			sets = mergeSets(sets, overlay)
		}
	}

	return resolveSets(root, operatorDir, sets), nil
}

// Resolve maps consumer-supplied selectors (set names or tags) against the
// registry's loaded sets, returning the matched sets and any selectors that
// matched nothing (REQ-01 / S-03).
func (r Registry) Resolve(selectors []string, tags []string) (matched []Set, unknown []string) {
	// Preserve the original selector-only behavior exactly.
	if len(tags) == 0 {
		for _, selector := range selectors {
			found := false
			for _, set := range r.Sets {
				if set.Name == selector {
					matched = append(matched, set)
					found = true
					break
				}
			}
			if !found {
				unknown = append(unknown, selector)
			}
		}
		return matched, unknown
	}

	selectedNames := make(map[string]bool, len(selectors))
	for _, selector := range selectors {
		selectedNames[selector] = true
	}
	selectedTags := make(map[string]bool, len(tags))
	for _, tag := range tags {
		selectedTags[tag] = true
	}

	matchedNames := make(map[string]bool, len(r.Sets))
	matchedTags := make(map[string]bool, len(tags))
	for _, set := range r.Sets {
		nameMatch := selectedNames[set.Name]
		tagMatch := false
		for _, tag := range set.Tags {
			if selectedTags[tag] {
				tagMatch = true
				matchedTags[tag] = true
			}
		}
		if nameMatch || tagMatch {
			matched = append(matched, set)
		}
		if nameMatch {
			matchedNames[set.Name] = true
		}
	}
	for _, selector := range selectors {
		if !matchedNames[selector] {
			unknown = append(unknown, selector)
		}
	}
	for _, tag := range tags {
		if !matchedTags[tag] {
			unknown = append(unknown, tag)
		}
	}
	return matched, unknown
}

// loadFile reads one resources.yaml, confined to projectsDir so a symlinked file
// cannot pull in content from outside the projects tree.
func loadFile(projectsDir, path string) ([]fileSet, bool, error) {
	data, err := pathconfine.ReadFile(projectsDir, path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}

	var registry fileRegistry
	if err := yaml.Unmarshal(data, &registry); err != nil {
		return nil, false, err
	}
	if err := validateSets(registry.Sets); err != nil {
		return nil, false, err
	}
	return registry.Sets, true, nil
}

// setNamePattern is the plain token a set name must be. Names come from the
// checkout and are rendered into the review, so a rejected one is never echoed.
var setNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func validateSets(sets []fileSet) error {
	names := make(map[string]struct{}, len(sets))
	for _, set := range sets {
		if !setNamePattern.MatchString(set.Name) {
			return errors.New("a resource set name must match ^[a-z0-9][a-z0-9_-]{0,63}$")
		}
		if _, exists := names[set.Name]; exists {
			return fmt.Errorf("duplicate resource set name %q", set.Name)
		}
		names[set.Name] = struct{}{}
		if set.Mode != ModeFull && set.Mode != ModeRetrieval {
			return fmt.Errorf("resource set %q has invalid or missing mode %q", set.Name, set.Mode)
		}
	}
	return nil
}

func mergeSets(canonical, overlay []fileSet) []fileSet {
	merged := append([]fileSet(nil), canonical...)
	positions := make(map[string]int, len(merged))
	for i, set := range merged {
		positions[set.Name] = i
	}
	for _, set := range overlay {
		if position, exists := positions[set.Name]; exists {
			merged[position] = set
			continue
		}
		positions[set.Name] = len(merged)
		merged = append(merged, set)
	}
	return merged
}

func resolveSets(repoRoot, operatorDir string, declarations []fileSet) Registry {
	registry := Registry{Sets: make([]Set, 0, len(declarations))}
	for _, declaration := range declarations {
		set := Set{
			Name:        declaration.Name,
			Root:        repoRoot,
			ProjectsDir: operatorDir,
			Tags:        declaration.Tags,
			Mode:        declaration.Mode,
			Include:     declaration.Include,
			Exclude:     declaration.Exclude,
		}
		for _, declaredPath := range declaration.Paths {
			resolved, reason := resolvePath(repoRoot, operatorDir, declaredPath)
			if reason != "" {
				registry.RejectedPaths = append(registry.RejectedPaths, RejectedPath{
					Set: declaration.Name, Path: declaredPath, Reason: reason,
				})
				continue
			}
			set.Paths = append(set.Paths, resolved)
		}
		registry.Sets = append(registry.Sets, set)
	}
	return registry
}

func resolvePath(repoRoot, operatorDir, declaredPath string) (string, string) {
	var resolved string
	if operatorDir != "" {
		mapped, err := pathconfine.MapProjectsPath(operatorDir, declaredPath)
		if err != nil {
			return "", "path must start with projects/ when the projects directory is absolute"
		}
		resolved = mapped
	} else {
		if filepath.IsAbs(declaredPath) {
			return "", "absolute paths are not allowed"
		}
		resolved = filepath.Join(repoRoot, filepath.Clean(declaredPath))
	}
	relative, err := filepath.Rel(repoRoot, resolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", "path escapes repository root"
	}
	if _, err := pathconfine.Resolve(repoRoot, resolved); err != nil {
		switch {
		case errors.Is(err, pathconfine.ErrEscapesRoot):
			return "", "path escapes repository root"
		case errors.Is(err, pathconfine.ErrSensitivePath):
			return "", "path names a hidden or secret file"
		case errors.Is(err, pathconfine.ErrNonCanonicalName):
			return "", "path name differs from the name on disk"
		case errors.Is(err, fs.ErrNotExist) && !hasDanglingSymlink(repoRoot, relative):
			// A plain missing path stays accepted; it is confined again at read time.
		default:
			return "", "path does not resolve inside repository root"
		}
	}
	return resolved, ""
}

// hasDanglingSymlink reports whether any existing component of relative
// (under root) is a dangling symlink. It is only consulted for a path that
// failed to resolve.
func hasDanglingSymlink(root, relative string) bool {
	current := root
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return false
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if _, err := filepath.EvalSymlinks(current); err != nil {
				return true
			}
		}
	}
	return false
}
