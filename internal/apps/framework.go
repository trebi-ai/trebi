package apps

import (
	"embed"
	"io/fs"
)

//go:generate go run ./gencatalog

//go:embed framework
var frameworkFS embed.FS

// FrameworkSkill is the name of the skill with the rules to build an app. The daemon writes it as a global skill at each start.
const FrameworkSkill = "trebi-apps"

// Framework is the folder of the framework skill, for SyncBuiltinSkill.
func Framework() fs.FS {
	sub, _ := fs.Sub(frameworkFS, "framework") // the folder is embedded, so Sub cannot fail
	return sub
}
