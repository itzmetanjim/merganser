package core

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/itzmetanjim/merganser/internal/db"
)

func TestTasks(t *testing.T) {
	a := newService(t)
	ctx := context.Background()
	a.DB.Exec(ctx, "DELETE FROM queue")
	find := func(kind string) []*Task {
		t.Helper()
		return must1(db.Many[Task](ctx, a.DB, "WHERE t.kind=? ORDER BY t.id", kind))(t)
	}

	// Work that puts itself back stays in the queue.
	ran := 0
	a.Handle("mirror", func(ctx context.Context, _ *Task) error {
		ran++
		return a.Later(ctx, "mirror", "1", nil, time.Hour)
	})
	ok(t, a.Later(ctx, "mirror", "1", nil, 0))
	a.Drain(ctx)
	l := find("mirror")
	if ran != 1 || len(l) != 1 || l[0].RunAt < db.Now()+3500 {
		t.Fatalf("ran %d times, then %+v", ran, l)
	}

	// Waiting twice is waiting once, for the earlier time.
	ok(t, a.Later(ctx, "mirror", "1", nil, 2*time.Hour))
	if l = find("mirror"); len(l) != 1 || l[0].RunAt > db.Now()+3700 {
		t.Fatalf("%+v", l)
	}
	ok(t, a.Later(ctx, "mirror", "1", nil, time.Minute))
	if l = find("mirror"); len(l) != 1 || l[0].RunAt > db.Now()+61 {
		t.Fatalf("%+v", l)
	}

	// What is asked for while the same work runs is done after it.
	ran = 0
	a.Handle("look", func(ctx context.Context, _ *Task) error {
		if ran++; ran == 1 {
			ok(t, a.Later(ctx, "look", "x", nil, 0))
			ok(t, a.Later(ctx, "look", "x", nil, 0))
			for _, x := range find("look") {
				if a.claim(ctx, x) {
					t.Error("the same work ran twice at once")
				}
			}
		}
		return nil
	})
	ok(t, a.Later(ctx, "look", "x", nil, 0))
	a.Drain(ctx)
	if ran != 2 || len(find("look")) != 0 {
		t.Fatalf("ran %d times", ran)
	}

	// The figures and the list of the administrators.
	works := false
	a.Handle("mail", func(context.Context, *Task) error {
		if works {
			return nil
		}
		return errors.New("no answer")
	})
	if all, failed := a.Waiting(ctx); all != 0 || failed != 0 {
		t.Fatalf("%d wait, %d failed", all, failed)
	}
	ok(t, a.Later(ctx, "mail", "", 1, 0))
	ok(t, a.Later(ctx, "mail", "", 2, time.Hour))
	a.Drain(ctx)
	if all, failed := a.Waiting(ctx); all != 2 || failed != 1 {
		t.Fatalf("%d wait, %d failed", all, failed)
	}
	l, regular, err := a.WaitingWork(ctx)
	if err != nil || len(l) != 2 || l[0].Error != "no answer" || l[0].Tries != 1 || len(regular) != 1 || regular[0].Kind != "mirror" {
		t.Fatalf("%v %+v %+v", err, l, regular)
	}
	works = true
	ok(t, a.RunNow(ctx, l[1].ID))
	a.Drain(ctx)
	ok(t, a.Drop(ctx, l[0].ID))
	fails(t, a.Drop(ctx, l[0].ID), 404, "done already")
	fails(t, a.RunNow(ctx, l[1].ID), 404, "done already")
	fails(t, a.Drop(ctx, regular[0].ID), 422, "again and again")
	if all, _ := a.Waiting(ctx); all != 0 || len(find("mirror")) != 1 {
		t.Fatalf("%d still wait", all)
	}
}
