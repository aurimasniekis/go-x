package approval_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	_ "modernc.org/sqlite"

	"github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// teams stands in for the application's directory of who may approve what.
func teams(_ context.Context, actor, approvers string, _ approval.Operation) (bool, error) {
	members := map[string][]string{"maintainers": {"maria", "marek"}, "security": {"sam"}}
	return slices.Contains(members[approvers], actor), nil
}

func deployment() approval.Operation {
	return approval.Operation{
		Requester:  "build-agent",
		Originator: "maria",
		Action:     "deploy",
		Resource:   "service/api",
		Parameters: map[string]any{"version": "1.4.0", "replicas": 3},
	}
}

func oneMaintainer() approval.Requirement {
	return approval.Requirement{Steps: []approval.Step{{Approvers: "maintainers", Count: 1}}}
}

// An agent asks, a person approves, and the approval is used once.
func Example() {
	ctx := context.Background()
	m, err := approval.New(approval.NewMemoryStore(), teams)
	if err != nil {
		log.Fatal(err)
	}

	r, err := m.Request(ctx, deployment(), oneMaintainer())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(r.State)

	// maria may approve the request of her own agent.
	r, err = m.Decide(ctx, r.ID, approval.Vote{Actor: "maria", Approve: true})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(r.State)

	// Build the operation from what is about to run.
	changed := deployment()
	changed.Parameters["replicas"] = 30
	_, err = m.Consume(ctx, r.ID, changed, oneMaintainer())
	fmt.Println(errors.Is(err, approval.ErrMismatch))

	r, err = m.Consume(ctx, r.ID, deployment(), oneMaintainer())
	fmt.Println(r.State, err)
	_, err = m.Consume(ctx, r.ID, deployment(), oneMaintainer())
	fmt.Println(errors.Is(err, approval.ErrUsed))
	// Output:
	// pending
	// approved
	// true
	// used <nil>
	// true
}

// The policy asks for more by the time the approval is used: nothing is spent,
// and the request collects what is missing.
func ExampleManager_Consume_currentRequirement() {
	ctx := context.Background()
	m, err := approval.New(approval.NewMemoryStore(), teams)
	if err != nil {
		log.Fatal(err)
	}
	r, err := m.Request(ctx, deployment(), oneMaintainer())
	if err != nil {
		log.Fatal(err)
	}
	if _, err := m.Decide(ctx, r.ID, approval.Vote{Actor: "maria", Approve: true}); err != nil {
		log.Fatal(err)
	}

	stricter := oneMaintainer()
	stricter.Steps = append(stricter.Steps, approval.Step{Approvers: "security", Count: 1})
	r, err = m.Consume(ctx, r.ID, deployment(), stricter)
	fmt.Println(errors.Is(err, approval.ErrInsufficient), r.State, r.Step)

	r, err = m.Decide(ctx, r.ID, approval.Vote{Actor: "sam", Approve: true})
	fmt.Println(r.State, err)
	r, err = m.Consume(ctx, r.ID, deployment(), stricter)
	fmt.Println(r.State, err)
	// Output:
	// true pending 2
	// approved <nil>
	// used <nil>
}

// Show an approver what the digest covers, not what the requester wrote about
// it.
func ExampleOperation_Summary() {
	summary, err := deployment().Summary()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Print(summary)
	// Output:
	// requester: "build-agent"
	// originator: "maria"
	// action: "deploy"
	// resource: "service/api"
	// parameters: {"replicas":3,"version":"1.4.0"}
	// digest: sha256:d2964cbcb081106d89c390fac269aced903d4d209824c4c152a5b24ca134e272
}

// Wait blocks until somebody decided, or for as long as the caller allows.
func ExampleManager_Wait() {
	ctx := context.Background()
	m, err := approval.New(approval.NewMemoryStore(), teams)
	if err != nil {
		log.Fatal(err)
	}
	r, err := m.Request(ctx, deployment(), oneMaintainer())
	if err != nil {
		log.Fatal(err)
	}
	go func() {
		if _, err := m.Decide(ctx, r.ID, approval.Vote{Actor: "marek", Comment: "not on a Friday"}); err != nil {
			log.Print(err)
		}
	}()
	r, err = m.Wait(ctx, r.ID, time.Minute)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(r.State, r.Decisions[0].Comment)
	// Output: rejected not on a Friday
}

// A SQLiteStore keeps requests, and spent uses, across restarts.
func ExampleNewSQLiteStore() {
	if err := listPending(); err != nil {
		log.Fatal(err)
	}
	// Output: 1 true <nil>
}

func listPending() error {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "approval")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	// FULL keeps a spent use spent through a power loss.
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"), sqlitedb.WithSynchronous(sqlitedb.SynchronousFull))
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if err := approval.Install(ctx, db); err != nil {
		return err
	}
	store, err := approval.NewSQLiteStore(db)
	if err != nil {
		return err
	}
	m, err := approval.New(store, teams)
	if err != nil {
		return err
	}
	r, err := m.Request(ctx, deployment(), oneMaintainer())
	if err != nil {
		return err
	}
	pending, err := m.List(ctx, approval.Filter{State: approval.Pending})
	fmt.Println(len(pending), pending[0].ID == r.ID, err)
	return nil
}

// ConsumeTx commits the use together with the application's own record of what
// it is about to do. The operation runs after the commit.
func ExampleManager_ConsumeTx() {
	if err := startRun(); err != nil {
		log.Fatal(err)
	}
	// Output: committed: run the deployment now
}

func startRun() error {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "approval")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if err := approval.Install(ctx, db); err != nil {
		return err
	}
	if _, err := db.Write().ExecContext(ctx, "CREATE TABLE runs (approval_id TEXT NOT NULL) STRICT"); err != nil {
		return err
	}
	store, err := approval.NewSQLiteStore(db)
	if err != nil {
		return err
	}
	m, err := approval.New(store, teams)
	if err != nil {
		return err
	}
	r, err := m.Request(ctx, deployment(), oneMaintainer())
	if err != nil {
		return err
	}
	if _, err := m.Decide(ctx, r.ID, approval.Vote{Actor: "marek", Approve: true}); err != nil {
		return err
	}

	err = db.Tx(ctx, "deploy.start", func(tx *sqlitedb.Tx) error {
		if _, err := m.ConsumeTx(ctx, tx, r.ID, deployment(), oneMaintainer()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO runs (approval_id) VALUES (?)", r.ID)
		return err
	})
	if err != nil {
		return err
	}
	fmt.Println("committed: run the deployment now")
	return nil
}
