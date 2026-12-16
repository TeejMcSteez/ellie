package archtest

// ModuleRules are the dependency rules from docs/ARCHITECTURE.md, under
// "Package layout and dependency rules".
// Arrows point down only: domain packages never import the gateway, the
// server or the run manager, and the agent core (provider, tool, agent)
// imports nothing outside itself. Add a package here when you create it.
var ModuleRules = Rules{
	"cmd/ellie": {
		"internal/agent", "internal/bus", "internal/chat", "internal/config",
		"internal/dispatch", "internal/gateway", "internal/gateway/remote", "internal/protocol",
		"internal/provider", "internal/provider/anthropic", "internal/provider/ollama",
		"internal/provider/openai", "internal/routine", "internal/run",
		"internal/server", "internal/store", "internal/task", "internal/tool",
		"internal/tool/builtin", "web",
	},

	// Leaves: no imports from this module.
	"internal/archtest": {},
	"internal/config":   {},
	"internal/protocol": {},
	"internal/provider": {},
	"internal/store":    {},
	"internal/tool":     {},
	"web":               {},
	"web/build":         {},

	"internal/bus": {"internal/protocol"},

	"internal/provider/wire":         {"internal/provider"},
	"internal/provider/anthropic":    {"internal/provider", "internal/provider/wire"},
	"internal/provider/ollama":       {"internal/provider", "internal/provider/wire"},
	"internal/provider/openai":       {"internal/provider", "internal/provider/wire"},
	"internal/provider/fake":         {"internal/provider"},
	"internal/provider/providertest": {"internal/provider"},
	"internal/tool/builtin":          {"internal/tool"},
	"internal/agent":                 {"internal/provider", "internal/tool"},
	"internal/agent/agenttest":       {"internal/agent", "internal/provider", "internal/tool"},

	"internal/run": {"internal/agent", "internal/bus", "internal/protocol", "internal/provider", "internal/tool"},

	"internal/chat":    {"internal/bus", "internal/protocol", "internal/store"},
	"internal/task":    {"internal/bus", "internal/protocol", "internal/store"},
	"internal/routine": {"internal/bus", "internal/protocol", "internal/store"},

	"internal/routine/routinetest": {},

	// dispatch is the one package that joins conversations and tasks to runs.
	"internal/dispatch": {
		"internal/agent", "internal/bus", "internal/chat", "internal/protocol", "internal/provider",
		"internal/run", "internal/task", "internal/tool", "internal/tool/builtin",
	},

	"internal/gateway": {
		"internal/bus", "internal/chat", "internal/dispatch", "internal/protocol", "internal/routine",
		"internal/run", "internal/task", "internal/tool/builtin",
	},
	"internal/gateway/remote": {"internal/bus", "internal/protocol"},
	"internal/server":         {"internal/protocol"},
}
