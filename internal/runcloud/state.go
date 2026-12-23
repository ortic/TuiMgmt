package runcloud

import (
	"encoding/json"

	"tuimgmt/internal/sys"
)

// StateFile records what the import did, so each stage can be run again
// and undone: which site folders it filled (a second copy may sync them
// and nothing else), what it stopped, set aside and changed.
const StateFile = "/etc/tuimgmt/runcloud-import.json"

// WorkDir keeps the packages for the cutover and the rollback, and nginx
// unpacked to test the configuration while RunCloud's nginx runs.
const WorkDir = "/var/lib/tuimgmt/runcloud"

// Phases of the import.
const (
	PhaseStaged  = "staged"  // tuimgmt's configuration is there, RunCloud serves
	PhaseCutover = "cutover" // tuimgmt serves, RunCloud's packages are still there
	PhaseCleaned = "cleaned" // RunCloud is gone
)

// State is StateFile.
type State struct {
	Copied map[string]string `json:"copied"` // site folder → app folder
	Phase  string            `json:"phase,omitempty"`
	// Apps and domains the user leaves out (import runcloud skip).
	Skip []string `json:"skip,omitempty"`
	// Domains of the sites the import made, and the apps' users.
	Sites []string `json:"sites,omitempty"`
	Users []string `json:"users,omitempty"`
	// RunCloud's services: enabled and running ones before the cutover.
	Enabled []string `json:"enabled,omitempty"`
	Active  []string `json:"active,omitempty"`
	// Firewalld was on before the cutover.
	Firewalld bool `json:"firewalld,omitempty"`
	// Files renamed to <file>.runcloud-import at the cutover (RunCloud's) or
	// at a rollback (tuimgmt's).
	SetAside []string `json:"set_aside,omitempty"`
	// Home folder modes before the cutover (user → octal).
	HomeModes map[string]string `json:"home_modes,omitempty"`
	// Database users that got a twin for localhost: their '%' account
	// goes at the clean-up.
	DBUsers []string `json:"db_users,omitempty"`
}

// LoadState reads StateFile; a missing one is an empty state.
func LoadState(f sys.Files) State {
	var st State
	if b, err := f.ReadFile(StateFile); err == nil {
		var keys map[string]json.RawMessage
		_ = json.Unmarshal(b, &keys)
		if _, ok := keys["copied"]; ok {
			_ = json.Unmarshal(b, &st)
		} else { // the first version kept only folder → app folder
			_ = json.Unmarshal(b, &st.Copied)
		}
	}
	if st.Copied == nil {
		st.Copied = map[string]string{}
	}
	if st.HomeModes == nil {
		st.HomeModes = map[string]string{}
	}
	return st
}

// Save writes StateFile.
func (st State) Save(f sys.Files) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	_, err = f.WriteFile(StateFile, append(b, '\n'), 0o600)
	return err
}

func addOnce(s []string, v string) []string {
	for _, x := range s {
		if x == v {
			return s
		}
	}
	return append(s, v)
}
