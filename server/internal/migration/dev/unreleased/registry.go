package unreleased

import "qingqiu-world-server/internal/migration/dev/unreleased/scripts"

// registered is the single authority over development revisions: it fixes the
// order, the revision number, and what each step executes. A committed
// persistent change appends one entry and its scripts/<revision>.sql and/or
// scripts/<revision>.go file; the file names are a readability convention, not
// a lookup rule. Earlier steps stay unchanged; a rebase creates a new commit
// identity and triggers rebuilding as needed. Fold the final effects into the
// next release migration and clear the list.
var registered = []Step{
	{
		BaseRelease:  "0.1.21",
		FromRevision: 0,
		Revision:     1,
		Description:  "Add LLM compatibility probe state",
		SQLPath:      "scripts/1.sql",
	},
	{
		BaseRelease:  "0.1.21",
		FromRevision: 1,
		Revision:     2,
		Description:  "Unify Action types, file roots, and world time",
		SQLPath:      "scripts/2.sql",
		Convert:      scripts.Convert2,
	},
	{
		BaseRelease:  "0.1.21",
		FromRevision: 2,
		Revision:     3,
		Description:  "Persist unique Agent deliveries for bounded queue access",
		Convert:      scripts.Convert3,
	},
	{
		BaseRelease:  "0.1.21",
		FromRevision: 3,
		Revision:     4,
		Description:  "Convert scheduled records and deliveries to Alarm reminders",
		Convert:      scripts.Convert4,
	},
}
