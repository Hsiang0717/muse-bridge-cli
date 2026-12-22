package docs

import _ "embed"

// PlaybookMD is the full Traditional Chinese user/operator playbook bundled into the exe.
//
//go:embed playbook.md
var PlaybookMD string

// PlaybookAgentMD is the concise agent-facing playbook reference bundled into the exe.
//
//go:embed playbook-agent.md
var PlaybookAgentMD string
