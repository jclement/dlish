package store

import (
	"errors"
	"fmt"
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
