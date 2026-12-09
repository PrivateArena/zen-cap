package automation

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"autodsl"
)

type Manager struct {
	scripts []Script
	dirPath string
	mu      sync.RWMutex
	// lastLoadErr remembers, per file, the last refusal loadScripts logged, so
	// the SAME broken YAML is named once and not on every GetAll() — the
	// hotkey picker calls GetAll (picker.go ← cli.go) and loadScripts re-scans
	// on each, which would otherwise print one log line per key press forever
	// (review R7). Cleared when a path loads again.
	lastLoadErr map[string]string
}

// reportLoadProblem logs a per-file refusal unless this exact file already
// reports this exact message. Called from loadScripts with m.mu held.
func (m *Manager) reportLoadProblem(name string, err error) {
	if m.lastLoadErr == nil {
		m.lastLoadErr = map[string]string{}
	}
	msg := err.Error()
	if prev, ok := m.lastLoadErr[name]; ok && prev == msg {
		return // same file, same refusal: already said
	}
	m.lastLoadErr[name] = msg
	log.Printf("[Automation] skipping %s: %v", name, err)
}

// NewManager creates a new automation manager and loads existing scripts from the directory.
func NewManager(dirPath string) (*Manager, error) {
	mgr := &Manager{
		dirPath: dirPath,
		scripts: make([]Script, 0),
	}

	if err := mgr.loadScripts(); err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("failed to load automations directory: %w", err)
		}
	}

	// Seed an example script if the directory is empty or has no yaml files
	if len(mgr.GetAll()) == 0 {
		example := Script{
			Name: "Example Reward Clicker",
			Window: &WindowTarget{
				Title: "MyGame",
			},
			Steps: []Step{
				{Action: "wait", Duration: "1s"},
				{Action: "click", X: 400, Y: 300, Button: "left"},
				{Action: "wait", Duration: "500ms"},
				{Action: "type", Text: "Hello, Zen-Cap!"},
				{Action: "key", Keys: "Return"},
			},
		}
		if err := mgr.Add(example); err != nil {
			return nil, fmt.Errorf("failed to seed example automation: %w", err)
		}
	}

	return mgr, nil
}

func (m *Manager) loadScripts() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, err := os.Stat(m.dirPath); os.IsNotExist(err) {
		return nil
	}

	files, err := os.ReadDir(m.dirPath)
	if err != nil {
		return err
	}

	var loaded []Script
	for _, file := range files {
		if file.IsDir() {
			continue
		}
		ext := filepath.Ext(file.Name())
		// Compared lowercased, the way ListStoredScripts compares: `Foo.YAML` is the
		// same kind of file as `Foo.yaml`, and a listing that reported it valid while the
		// loader refused to even open it left the two disagreeing about what exists
		// (2026-12-02 review). Keep this rule in step with scripts.go.
		if low := strings.ToLower(ext); low != ".yaml" && low != ".yml" {
			continue
		}

		path := filepath.Join(m.dirPath, file.Name())
		// Bounded read (plan P2): this path re-runs on every GetAll — the hotkey
		// picker reaches it — so an unbounded os.ReadFile here let one stray
		// multi-gigabyte file in automations/ OOM the daemon on a key press. The
		// size bound and the refusal are autodsl.ReadFile's; the limit is the
		// listing's limit, so the two views of a file cannot disagree.
		data, err := autodsl.ReadFile(path)
		if err != nil {
			// F9: silence here is how a GUI-saved broken file *vanishes* from the
			// picker — and if it was the only one, NewManager then seeds the
			// example script over the top of the user's directory. Name the file
			// and the reason; keep skipping it. Memoised (reportLoadProblem):
			// GetAll re-scans on every hotkey press, and one broken YAML must
			// not print one line every time.
			m.reportLoadProblem(file.Name(), err)
			continue
		}

		var script Script
		if err := yaml.Unmarshal(data, &script); err != nil {
			// Same "yaml: %v" message the non-memoised log printed.
			m.reportLoadProblem(file.Name(), fmt.Errorf("yaml: %v", err))
			continue
		}
		// This path loads again: forget its last refusal so a future break in
		// the same file is logged again (the memo only suppresses repeats).
		delete(m.lastLoadErr, file.Name())

		// Ensure name is populated
		if script.Name == "" {
			script.Name = strings.TrimSuffix(file.Name(), ext)
		}

		loaded = append(loaded, script)
	}

	m.scripts = loaded
	return nil
}

// Save saves all in-memory scripts into separate YAML files inside the directory.
func (m *Manager) Save() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := os.MkdirAll(m.dirPath, 0755); err != nil {
		return err
	}

	for _, script := range m.scripts {
		fileName := sanitizeFileName(script.Name) + ".yaml"
		path := filepath.Join(m.dirPath, fileName)
		data, err := yaml.Marshal(script)
		if err != nil {
			return err
		}
		if err := os.WriteFile(path, data, 0644); err != nil {
			return err
		}
	}
	return nil
}

// GetAll returns a copy of all loaded scripts, hot-reloading from the folder first.
func (m *Manager) GetAll() []Script {
	_ = m.loadScripts()

	m.mu.RLock()
	defer m.mu.RUnlock()

	res := make([]Script, len(m.scripts))
	copy(res, m.scripts)
	return res
}

// Add appends and saves a new script in its own file.
func (m *Manager) Add(script Script) error {
	m.mu.Lock()
	m.scripts = append(m.scripts, script)
	m.mu.Unlock()

	return m.Save()
}

func sanitizeFileName(name string) string {
	// Moved to autodsl.SanitizeFileName so the GUI's New-script path and the
	// manager's Save agree on one rule (plan step 12); this is the forwarder.
	return autodsl.SanitizeFileName(name)
}
