// Command atomicitychild runs dbos.AtomicityWorkflow's one step in its
// own OS process, for TestAtomicity_AppRowAndStepCheckpoint's
// "interrupted" case (spike/dbos/sqlite_test.go): after the application
// row's own commit lands, it writes a marker file and then blocks
// forever, so the test can SIGKILL this process at that exact point --
// strictly between the app commit and whatever DBOS's own step-checkpoint
// commit would otherwise do once the step function returned, which this
// process never reaches.
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"
	_ "github.com/dbos-inc/dbos-transact-golang/dbos/driver/sqlite" // registers the "sqlite" database/sql driver name Config.SQLiteSystemDB needs
	"github.com/onrise-factory/runtime/spike/dbos"
)

func main() {
	dbPath := flag.String("db", "", "sqlite file path shared by the system db and the app db")
	attemptID := flag.String("attempt", "", "attempt/workflow id")
	markerPath := flag.String("marker", "", "file to create once the app row's own commit has landed; this process then blocks forever, waiting to be killed")
	flag.Parse()

	if *dbPath == "" || *attemptID == "" || *markerPath == "" {
		fmt.Fprintln(os.Stderr, "atomicitychild: -db, -attempt and -marker are all required")
		os.Exit(2)
	}

	// Match the busy timeout and immediate write lock used by DBOS's SQLite pool.
	dsn := *dbPath + "?_txlock=immediate&_pragma=busy_timeout(5000)"
	sysDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		fmt.Fprintln(os.Stderr, "atomicitychild:", err)
		os.Exit(1)
	}
	defer func() { _ = sysDB.Close() }()

	appDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		fmt.Fprintln(os.Stderr, "atomicitychild:", err)
		os.Exit(1)
	}
	defer func() { _ = appDB.Close() }()

	if _, err := appDB.Exec("CREATE TABLE IF NOT EXISTS app_marker(attempt TEXT PRIMARY KEY)"); err != nil {
		fmt.Fprintln(os.Stderr, "atomicitychild:", err)
		os.Exit(1)
	}

	dbos.RegisterAtomicityAttempt(*attemptID, appDB, func() error {
		if err := os.WriteFile(*markerPath, []byte("committed\n"), 0o600); err != nil { //nolint:gosec // markerPath is a test-controlled temp-dir path, never external input
			return err
		}
		select {} // block forever: the test SIGKILLs this process from here, never letting this step function return
	})

	ctx, err := tdbos.NewContext(context.Background(), tdbos.Config{
		AppName:        "onrise-p0-06-dbos-spike-atomicity",
		SQLiteSystemDB: sysDB,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "atomicitychild:", err)
		os.Exit(1)
	}
	tdbos.RegisterWorkflow(ctx, dbos.AtomicityWorkflow)
	if err := ctx.Launch(); err != nil {
		fmt.Fprintln(os.Stderr, "atomicitychild:", err)
		os.Exit(1)
	}

	handle, err := tdbos.RunWorkflow(ctx, dbos.AtomicityWorkflow, dbos.AtomicityInput{AttemptID: *attemptID}, tdbos.WithWorkflowID(*attemptID))
	if err != nil {
		fmt.Fprintln(os.Stderr, "atomicitychild:", err)
		os.Exit(1)
	}
	if _, err := handle.GetResult(); err != nil {
		fmt.Fprintln(os.Stderr, "atomicitychild:", err)
		os.Exit(1)
	}
}
