package dal_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"gosuda.org/dalbang/internal/dal"
	"gosuda.org/dalbang/internal/port"
)

// TestRepo_SweepBlobs_forgetsTheHoldsOfEndedTasks: the sweep drops the
// holds of a task that has ended, whether or not their blobs are still
// stored, and keeps those of a task that has not, so the holds never outgrow
// the tasks under way.
func TestRepo_SweepBlobs_forgetsTheHoldsOfEndedTasks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dalbang.db")
	repo := openRepo(t, path)
	now := time.Now()

	holdWithTwoTasks(t, repo, port.BlobRefOf([]byte("held by both")), now)

	if _, err := repo.SweepBlobs(t.Context(), now.Add(time.Hour)); err != nil {
		t.Fatalf("SweepBlobs: %v", err)
	}

	if held := heldBy(t, path); len(held) != 1 || held[0] != "task-open" {
		t.Errorf("after the sweep the holds belong to %v, want only task-open", held)
	}
}

// holdWithTwoTasks stores two bots of one account, a task of each that
// holds ref, and ends the first.
func holdWithTwoTasks(t *testing.T, repo *dal.Repo, ref port.BlobRef, now time.Time) {
	t.Helper()

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		account := port.Account{ID: "acc-1", Email: "ada@example.com", Name: "Ada", Role: port.RoleAdmin, CreatedAt: now}
		if err := tx.CreateAccount(ctx, account, "hash"); err != nil {
			return err
		}

		for task, bot := range map[port.TaskID]port.BotID{"task-ended": "bot-1", "task-open": "bot-2"} {
			b := port.Bot{ID: bot, Owner: "acc-1", Name: string(bot), Model: port.ModelRef{Provider: port.ProviderXAI, ID: "grok-4.7"}, Status: port.BotActive, CreatedAt: now}
			rec := port.TaskRecord{ID: task, Bot: bot, Status: port.TaskStatus{State: port.TaskWorking}, Origin: port.OriginChat, CreatedAt: now}

			for _, err := range []error{tx.CreateBot(ctx, b), tx.CreateTask(ctx, rec), tx.HoldBlobs(ctx, task, ref)} {
				if err != nil {
					return err
				}
			}
		}

		return tx.SetTaskStatus(ctx, "task-ended", port.TaskStatus{State: port.TaskDone})
	})
	if err != nil {
		t.Fatalf("set up the tasks: %v", err)
	}
}

// heldBy returns the tasks that own a hold in the database at path, which it
// reads beside the repo, in order.
func heldBy(t *testing.T, path string) []string {
	t.Helper()

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	rows, err := db.QueryContext(t.Context(), `SELECT task FROM task_blobs ORDER BY task`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()

	var tasks []string

	for rows.Next() {
		var task string
		if err := rows.Scan(&task); err != nil {
			t.Fatal(err)
		}

		tasks = append(tasks, task)
	}

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	return tasks
}
