package httpapi

import (
	"net/http"

	"handful/internal/core"
)

// engineView says whether this computer has the program that runs an engine.
type engineView struct {
	Installed bool `json:"installed"`
}

// engines reports, for Codex and Antigravity, whether LookPath finds the
// program that the server runs for them: the running value of its setting.
// The UI asks each time the user opens a place to pick an engine, so a
// program installed since shows without a restart.
func (s *server) engines(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]engineView{
		core.EngineCodex:       {Installed: s.programFound("codexAcp")},
		core.EngineAntigravity: {Installed: s.programFound("agy")},
	})
}

// programFound reports whether LookPath finds the program of setting key.
func (s *server) programFound(key string) bool {
	if s.settings.LookPath == nil {
		return false
	}
	program, _ := s.settings.Running[key].(string)
	_, err := s.settings.LookPath(program)
	return err == nil
}
