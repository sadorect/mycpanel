package mail

import "github.com/sadorect/mycpanel/agent/internal/mutate"

// limitFiles are rspamd files for the sending limits (part of spam filtering).
func (m *Manager) limitFiles(s Setup) map[string]string { return nil }

// limitScriptStep writes the sending-limit script when it changed.
func (m *Manager) limitScriptStep(s Setup) (mutate.Step, bool) { return mutate.Step{}, false }
