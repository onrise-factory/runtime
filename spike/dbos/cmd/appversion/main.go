// Command appversion prints this build's own DBOS ApplicationVersion to
// stdout and exits. It blank-imports spike/dbos so that building it under
// different version_*.go build tags (e.g. -tags=dbosdefaultversion vs.
// -tags=dbosstepv2,dbosdefaultversion) produces a genuinely different
// compiled binary -- DBOS's own default (unset ApplicationVersion) is a
// hash of the whole executable's bytes (dbos.go's computeApplicationVersion
// / getBinaryHash), not of any one package's source, so the two tagged
// builds of this helper must actually differ in content for their default
// versions to differ for a real reason, not a cosmetic one.
//
// This exists only for TestUpgrade_DefaultVersion_SkipsRecovery (owner
// decision 2a) to independently confirm that two builds DBOS's own default
// versioning tells apart really do compute two different version strings,
// rather than asserting that from the recovery outcome alone.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"
	_ "github.com/dbos-inc/dbos-transact-golang/dbos/driver/sqlite" // registers the "sqlite" database/sql driver name Config.SQLiteSystemDB needs
	_ "github.com/onrise-factory/runtime/spike/dbos"                // pulls in whichever version_*.go this build's tags select, so this binary's own bytes differ between tag variants
)

func main() {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer func() { _ = db.Close() }()

	ctx, err := tdbos.NewContext(context.Background(), tdbos.Config{
		AppName:        "onrise-p0-06-dbos-spike",
		SQLiteSystemDB: db,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	fmt.Println(ctx.GetApplicationVersion())
}
