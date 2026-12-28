package store

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestRefileStop(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	list := []MoveWork{{ID: 1, Title: "First", Plan: []byte("one")}, {ID: 2, Title: "Second", Plan: []byte("two")}}
	must(t, s.BeginMove(ctx, list))
	if err := s.BeginMove(ctx, list); !errors.Is(err, ErrJobOpen) {
		t.Fatal(err)
	}
	first, err := s.NextMove(ctx)
	must(t, err)
	j := MoveJournal{s, first.Seq}
	must(t, j.Save(ctx, []byte("begun")))
	must(t, s.StopMove(ctx))
	left, err := s.NextMove(ctx)
	must(t, err)
	if left.ID != 1 || string(left.Journal) != "begun" {
		t.Fatal(left)
	}
	must(t, s.FinishMove(ctx, left.Seq, "stayed"))
	r, err := s.MoveReport(ctx)
	must(t, err)
	if r.Total != 2 || r.Waiting != 0 || len(r.Problems) != 2 {
		t.Fatal(r)
	}
	must(t, s.ForgetMove(ctx))
	if _, err = s.NextMove(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestRefileEpisodePreview(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	date := time.Date(2025, 5, 1, 12, 0, 0, 0, time.UTC)
	var ids []int64
	for i := range 101 {
		ids = append(ids, addItem(t, s, fmt.Sprint(i), date).ID)
	}
	preview, err := s.PreviewEpisodes(ctx, "show", false, ids)
	must(t, err)
	for _, id := range ids {
		item, err := s.GetItem(ctx, id)
		must(t, err)
		if item.Episode != 0 {
			t.Fatal("preview reserved a number", item)
		}
	}
	allocated, err := s.AllocateEpisodes(ctx, "show", false, ids)
	must(t, err)
	for i, item := range allocated {
		if item.Episode != preview[i].Episode || item.Season != preview[i].Season {
			t.Fatal(item, preview[i])
		}
	}
}

func TestRefileDeferred(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	first := MoveWork{ID: 1, Title: "Lost disk", Plan: []byte("both paths")}
	next := MoveWork{ID: 2, Title: "Healthy disk", Plan: []byte("ready")}
	must(t, s.BeginMove(ctx, []MoveWork{first, next}))
	w, err := s.NextMove(ctx)
	must(t, err)
	must(t, (MoveJournal{Store: s, Seq: w.Seq}).Save(ctx, []byte("private paths")))
	must(t, s.DeferMove(ctx, w.Seq, "Disk away."))
	other, err := s.NextMove(ctx)
	must(t, err)
	if other.ID != next.ID {
		t.Fatal(other)
	}
	must(t, s.FinishMove(ctx, other.Seq, "moved"))
	must(t, s.BeginMove(ctx, []MoveWork{next}))
	must(t, s.StopMove(ctx))
	must(t, s.ForgetMove(ctx))
	must(t, s.RetryMoves(ctx, false))
	if _, err = s.NextMove(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	c.advance(11 * time.Minute)
	must(t, s.RetryMoves(ctx, false))
	w, err = s.NextMove(ctx)
	must(t, err)
	if string(w.Plan) != "both paths" || string(w.Journal) != "private paths" {
		t.Fatal(w)
	}
}

func TestRefileReleaseExpiry(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	show, ids := keeping(t, s, Keep{Last: 1, Unwatched: true})
	must(t, s.BeginMove(ctx, []MoveWork{{ID: ids[3], Title: "paused", Plan: []byte("plan")}}))
	n, e := s.NextMove(ctx)
	must(t, e)
	must(t, s.DeferMove(ctx, n.Seq, "away"))
	gone, e := s.Expire(ctx, show.ID, ids, true)
	must(t, e)
	if len(gone) != 3 || slices.Contains(gone, ids[3]) {
		t.Fatal(gone)
	}
	other := films
	other.ID = "another"
	sub, tally := addShow(t, s, other, true, listed("f", "g", "h"))
	arrive(t, s, tally.Added...)
	change(t, s, "UPDATE show SET subscribed_at=? WHERE id=?", s.now().AddDate(0, 0, -100).UnixMilli(), sub.ID)
	sub.Keep = show.Keep
	save(t, s, sub)
	if also := expire(t, s, sub.ID, nil, true); len(also) != 2 {
		t.Fatal("blocked another subscription", also)
	}

}

func TestRefileReleaseUntouched(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	first := MoveWork{ID: 1, Title: "first", Plan: []byte("plan")}
	second := MoveWork{ID: 2, Title: "other", Plan: []byte("later")}
	must(t, s.BeginMove(ctx, []MoveWork{first, second}))
	row, e := s.NextMove(ctx)
	must(t, e)
	must(t, s.DeferMove(ctx, row.Seq, "away"))
	must(t, s.GiveUpMoves(ctx))
	r, e := s.MoveReport(ctx)
	must(t, e)
	if r.Total != 1 || r.Waiting != 1 || r.Deferred != 0 {
		t.Fatal(r)
	}
	next, e := s.NextMove(ctx)
	must(t, e)
	if next.ID != 2 {
		t.Fatal(next)
	}
}
