package lane

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"

	"gopkg.in/yaml.v3"
	"mrinspect/internal/pathconfine"
)

type fileRegistry struct {
	Lanes []fileLane `yaml:"lanes"`
}

type fileLane struct {
	ID        string         `yaml:"id"`
	Enabled   *bool          `yaml:"enabled"`
	Template  string         `yaml:"template"`
	Intent    string         `yaml:"intent"`
	Resources *fileResources `yaml:"resources"`
	TopK      int            `yaml:"topK"`
	Model     string         `yaml:"model"`
}

type fileResources struct {
	Sets []string `yaml:"sets"`
	Tags []string `yaml:"tags"`
}

// DefaultLaneTopK is the retrieval TopK applied when a lane declaration
// omits topK (or declares it as 0/negative). topK is optional in
// lanes.yaml, but the rag retriever treats TopK <= 0 as "return nothing" —
// without this default, an out-of-the-box lane with no declared topK would
// silently retrieve zero chunks instead of using a sane default.
const DefaultLaneTopK = 8

// Resources selects resource sets by explicit name and by tag.
type Resources struct {
	Sets []string
	Tags []string
}

// Lane is one ordered declaration from the lane registry.
type Lane struct {
	ID        string
	Enabled   bool
	Template  string
	Intent    string
	Resources Resources
	TopK      int
	Model     string

	// root is the repository root the lane was loaded from; Compose confines
	// the template to it. With an absolute projectsDir it is that directory.
	root string
	// projectsDir is the operator-set absolute (or non-default relative) projects directory the lane was
	// loaded from; empty for the default projects directory under root.
	projectsDir string
}

// Registry is the ordered result of loading canonical and per-system lanes.
type Registry struct {
	Lanes []Lane
}

// Load reads projects/lanes.yaml (canonical) under repoRoot and merges the
// per-system overlay projects/<system>/lanes.yaml when system is non-empty.
// Overlay declarations replace canonical lanes by ID without changing their
// positions; new overlay lanes append in declaration order (REQ-01).
func Load(repoRoot, system string) (Registry, error) {
	return LoadWithProjectsDir(repoRoot, "projects", system)
}

// LoadWithProjectsDir is Load for a configured projects directory. A relative
// projectsDir keeps the layout Load documents. An absolute one was set by the
// operator: lanes.yaml is read from it, a template declared as projects/...
// is mapped onto it and confined to it, any other template is rejected, and
// nothing is read from repoRoot.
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
			// Confined to root by CheckProjectsDir above and at every read;
			// declarations map onto it like an operator-set directory.
			operatorDir = projectsDir
		}
	}

	canonical, found, err := loadFile(projectsDir, filepath.Join(projectsDir, "lanes.yaml"))
	if err != nil {
		return Registry{}, fmt.Errorf("Load: canonical lanes: %w", err)
	}
	if !found {
		return Registry{}, nil
	}

	lanes := canonical
	if system != "" {
		overlay, found, err := loadFile(projectsDir, filepath.Join(projectsDir, system, "lanes.yaml"))
		if err != nil {
			return Registry{}, fmt.Errorf("Load: system lanes: %w", err)
		}
		if found {
			lanes = mergeLanes(lanes, overlay)
		}
	}

	for i := range lanes {
		if operatorDir != "" {
			if _, err := pathconfine.MapProjectsPath(operatorDir, lanes[i].Template); err != nil {
				return Registry{}, errors.New("Load: a lane template must start with projects/ when the projects directory is absolute")
			}
		} else if err := checkTemplate(root, lanes[i]); err != nil {
			return Registry{}, fmt.Errorf("Load: %w", err)
		}
		lanes[i].root = root
		lanes[i].projectsDir = operatorDir
	}

	return Registry{Lanes: lanes}, nil
}

// checkTemplate rejects a template path that leaves root lexically; symlinks
// are checked when the template is read.
func checkTemplate(root string, declaration Lane) error {
	template := declaration.Template
	if filepath.IsAbs(template) {
		rel, err := filepath.Rel(root, template)
		if err != nil || !filepath.IsLocal(rel) {
			return fmt.Errorf("lane id %q template %q is outside the repository root", declaration.ID, template)
		}
		return nil
	}
	if !filepath.IsLocal(template) {
		return fmt.Errorf("lane id %q template %q must stay inside the repository root", declaration.ID, template)
	}
	return nil
}

// loadFile reads one lanes.yaml, confined to projectsDir so a symlinked file
// cannot pull in content from outside the projects tree.
func loadFile(projectsDir, path string) ([]Lane, bool, error) {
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
	if err := validateLanes(registry.Lanes); err != nil {
		return nil, false, err
	}
	return convertLanes(registry.Lanes), true, nil
}

// laneIDPattern is the plain token a lane ID must be. IDs come from the
// checkout and are rendered into the review, so a rejected one is never echoed.
var laneIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func validateLanes(lanes []fileLane) error {
	ids := make(map[string]struct{}, len(lanes))
	for _, lane := range lanes {
		if len(lane.ID) == 0 {
			return missingFieldError(lane.ID, "id")
		}
		if !laneIDPattern.MatchString(lane.ID) {
			return errors.New("a lane id must match ^[a-z0-9][a-z0-9_-]{0,63}$")
		}
		if _, exists := ids[lane.ID]; exists {
			return fmt.Errorf("duplicate lane id %q", lane.ID)
		}
		ids[lane.ID] = struct{}{}
		if lane.Enabled == nil {
			return missingFieldError(lane.ID, "enabled")
		}
		if lane.Template == "" {
			return missingFieldError(lane.ID, "template")
		}
		if lane.Intent == "" {
			return missingFieldError(lane.ID, "intent")
		}
		if lane.Resources == nil {
			return missingFieldError(lane.ID, "resources")
		}
	}
	return nil
}

func missingFieldError(id, field string) error {
	if id == "" {
		id = "<missing>"
	}
	return fmt.Errorf("lane id %q is missing required field %q", id, field)
}

func convertLanes(declarations []fileLane) []Lane {
	lanes := make([]Lane, 0, len(declarations))
	for _, declaration := range declarations {
		topK := declaration.TopK
		if topK <= 0 {
			topK = DefaultLaneTopK
		}
		lanes = append(lanes, Lane{
			ID:       declaration.ID,
			Enabled:  *declaration.Enabled,
			Template: declaration.Template,
			Intent:   declaration.Intent,
			Resources: Resources{
				Sets: declaration.Resources.Sets,
				Tags: declaration.Resources.Tags,
			},
			TopK:  topK,
			Model: declaration.Model,
		})
	}
	return lanes
}

func mergeLanes(canonical, overlay []Lane) []Lane {
	merged := append([]Lane(nil), canonical...)
	positions := make(map[string]int, len(merged))
	for i, lane := range merged {
		positions[lane.ID] = i
	}
	for _, lane := range overlay {
		if position, exists := positions[lane.ID]; exists {
			merged[position] = lane
			continue
		}
		positions[lane.ID] = len(merged)
		merged = append(merged, lane)
	}
	return merged
}
