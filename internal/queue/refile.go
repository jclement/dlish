package queue

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/routing"
	"github.com/jclement/dlish/internal/store"
)

type MoveScope struct {
	Items           []int64
	Places          []store.ShowPlace
	Subscriptions   []int64
	Library, Target int64
	Rules           bool
}

type MoveVideo struct {
	ID                   int64
	Title, From, To, Why string
	Files                []string
	Removes              bool
}

type MovePlan struct {
	Videos []MoveVideo
	Stay   int
	Token  string
	work   []store.MoveWork
}

type moveSpec struct {
	From, To                         model.Library
	Identity, Key, Folder, OldFolder string
	Season, Episode                  int
	SiteNumbers, CompleteShow        bool
	Route                            store.Route
	Files, Shared, Stay              []store.File
	Transfers                        []filing.Transfer
}

// Playing protects a video from the first read through the last byte sent.
func (q *Queue) Playing(id int64) (func(), bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.switching[id] {
		return nil, false
	}
	if q.viewers == nil {
		q.viewers = map[int64]int{}
	}
	q.viewers[id]++
	return func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.viewers[id]--
		if q.viewers[id] == 0 {
			delete(q.viewers, id)
		}
	}, true
}

func (q *Queue) requestDeletion(id int64) func() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.deletingMoves == nil {
		q.deletingMoves = map[int64]int{}
	}
	q.deletingMoves[id]++
	return func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.deletingMoves[id]--
		if q.deletingMoves[id] == 0 {
			delete(q.deletingMoves, id)
		}
	}
}

var errPlaying = errors.New("this video is playing")

func (q *Queue) canMove(ctx context.Context, id int64) error {
	q.mu.Lock()
	playing := q.viewers[id] > 0
	deleting := q.deletingMoves[id] > 0
	q.mu.Unlock()
	if deleting {
		return errors.New("this video is waiting for deletion")
	}
	if playing {
		return errPlaying
	}
	busy, err := q.Store.MoveBusy(ctx, id)
	if err != nil {
		return err
	}
	if busy {
		return errors.New("this video is in the queue, missing or waiting for deletion")
	}
	return nil
}

func (q *Queue) moveItems(ctx context.Context, s MoveScope) ([]store.Item, error) {
	if s.Library != 0 {
		items, err := q.Store.ListItems(ctx, store.ItemQuery{LibraryID: s.Library, States: []model.ItemState{model.ItemHave}, IncludeWantedCopies: true, Limit: -1})
		return items, err
	}
	ids := slices.Clone(s.Items)
	for _, place := range s.Places {
		show, err := q.Store.GetFiledShow(ctx, place.LibraryID, place.SeriesKey)
		if err != nil {
			return nil, err
		}
		for _, card := range show.Episodes {
			ids = append(ids, card.ItemID)
		}
	}
	for _, id := range s.Subscriptions {
		items, err := q.Store.ListItems(ctx, store.ItemQuery{ShowID: id, States: []model.ItemState{model.ItemHave}, IncludeWantedCopies: true, Limit: -1})
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if item.ShowID == id {
				ids = append(ids, item.ID)
			}
		}
	}
	slices.Sort(ids)
	var items []store.Item
	for _, id := range slices.Compact(ids) {
		item, err := q.Store.GetItem(ctx, id)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

// destinations applies a subscription choice to its episodes and evaluates
// one-off links separately. A person's explicit target wins in both cases.
func (q *Queue) destinations(ctx context.Context, s MoveScope, items []store.Item) ([]moveSpec, error) {
	libs, err := q.Store.ListLibraries(ctx)
	if err != nil {
		return nil, err
	}
	rules, err := q.Store.ListRules(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[int64]model.Library{}
	var fallback int64
	for _, lib := range libs {
		byID[lib.ID] = lib
		if lib.IsDefault {
			fallback = lib.ID
		}
	}

	specs := make([]moveSpec, len(items))
	bySeries := map[string][]int64{}
	indexes := map[int64]int{}
	for i, item := range items {
		spec := moveSpec{From: byID[item.Route.LibraryID], Identity: item.Media.Extractor + ":" + item.Media.ID, Route: item.Route}
		if s.Target != 0 {
			spec.Route = store.Route{LibraryID: s.Target, Reason: "You chose this library."}
		} else if s.Rules && item.ShowID == 0 {
			match := routing.Evaluate(&item.Media, model.SourceOneOff, nil, rules, fallback)
			spec.Route = store.Route{LibraryID: match.LibraryID, RuleID: match.RuleID, Reason: match.Text}
		} else if s.Rules {
			show, e := q.Store.GetShow(ctx, item.ShowID)
			if e != nil {
				return nil, e
			}
			if show.LibraryID != 0 {
				spec.Route = store.Route{LibraryID: show.LibraryID, Reason: "The library of this show."}
			}
		}
		spec.To = byID[spec.Route.LibraryID]

		if spec.To.Layout == model.LayoutShow && item.Episode == 0 {
			listing, err := q.listingOf(ctx, item)
			if err != nil {
				return nil, err
			}
			req := filing.Request{Media: item.Media, Playlist: listing}
			spec.Key = req.SeriesKey()
			spec.SiteNumbers = usesSiteNumbers(listing)
			bySeries[spec.Key] = append(bySeries[spec.Key], item.ID)
			indexes[item.ID] = i
		}
		specs[i] = spec
	}
	for key, ids := range bySeries {
		numbered, err := q.Store.PreviewEpisodes(ctx, key, specs[indexes[ids[0]]].SiteNumbers, ids)
		if err != nil {
			return nil, err
		}
		for _, item := range numbered {
			spec := &specs[indexes[item.ID]]
			spec.Season, spec.Episode = item.Season, item.Episode
		}
	}
	return specs, nil
}

// PlanMove binds the answer to what was on disk and on record. Even an
// unchanged path can now refer to a different video or have new subtitles.
func (q *Queue) PlanMove(ctx context.Context, s MoveScope) (MovePlan, error) {
	var plan MovePlan
	items, err := q.moveItems(ctx, s)
	if err != nil {
		return plan, err
	}
	specs, err := q.destinations(ctx, s, items)
	if err != nil {
		return plan, err
	}

	selected := map[store.ShowPlace]int{}
	group := map[int64]store.ShowPlace{}
	rename := map[store.ShowPlace]bool{}
	for _, item := range items {
		place := store.ShowPlace{LibraryID: item.Route.LibraryID, SeriesKey: item.SeriesKey}

		selected[place]++
		group[item.ID] = place
	}
	if len(s.Subscriptions) > 0 || len(s.Items) > 0 {
		for place, n := range selected {
			if place.SeriesKey == "" {
				continue
			}
			show, e := q.Store.GetFiledShow(ctx, place.LibraryID, place.SeriesKey)
			if e == nil && len(show.Episodes) == n {
				s.Places = append(s.Places, place)
			}
		}
	}
	folders := map[store.ShowPlace]string{}
	targets := map[string]int64{}
	clashes := map[int64]bool{}

	blocked := map[store.ShowPlace]bool{}

	// Plan episodes first. The show can finish with the last outstanding
	// transfer, even if the selection order changed after a stop. If only
	// the reservation and artwork remain, plan them on their own.
	problems := make([]error, len(items))
	finish := map[store.ShowPlace]int{}
	for i, item := range items {
		place := group[item.ID]
		whole := item.SeriesKey != "" && (s.Library != 0 || slices.Contains(s.Places, place))
		p := &specs[i]
		problems[i] = q.planMoveVideo(ctx, item, p, whole, folders)
		if !whole || p.From.Layout != model.LayoutShow || p.From.ID == p.To.ID && p.Folder == p.OldFolder {
			continue
		}
		rename[place] = true
		if _, exists := finish[place]; !exists || len(p.Transfers) > 0 {
			finish[place] = i
		}
	}
	for _, i := range finish {
		if problems[i] != nil {
			continue
		}
		specs[i].CompleteShow = true
		problems[i] = q.planMoveVideo(ctx, items[i], &specs[i], true, folders)
	}
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	for i, item := range items {
		if err = ctx.Err(); err != nil {
			return plan, err
		}
		place := store.ShowPlace{LibraryID: item.Route.LibraryID, SeriesKey: item.SeriesKey}
		one := MoveVideo{ID: item.ID, Title: item.Media.Title}
		spec := specs[i]
		err = problems[i]
		for _, file := range spec.Files {
			if file.Kind == string(filing.FileMedia) {
				one.From = filepath.Join(spec.From.Path, file.Path)
			}
		}
		if err != nil {
			one.Why = Sentence(err)
			blocked[place] = true
		} else if len(spec.Transfers) == 0 {
			plan.Stay++
		} else {
			one.To = filepath.Join(spec.To.Path, spec.Transfers[len(spec.Transfers)-1].To)
			for _, transfer := range spec.Transfers {
				old := transfer.Source.Path
				if old != "" {
					old = filepath.Join(spec.From.Path, old)
				}
				next := filepath.Join(spec.To.Path, transfer.To)
				switch {
				case transfer.Content != nil && old != "":
					kept := old
					if transfer.Backup != "" {
						kept = filepath.Join(spec.From.Path, transfer.Backup)
					}
					one.Files = append(one.Files, "Rewrite "+next+". Keep the previous version at "+kept)
				case transfer.Content != nil:
					one.Files = append(one.Files, "Create "+next)
				case old != next:
					one.Files = append(one.Files, old+" → "+next)
					one.Removes = one.Removes || spec.From.ID != spec.To.ID
				}
			}
			for _, f := range spec.Stay {
				one.Files = append(one.Files, "Leave "+filepath.Join(spec.From.Path, f.Path)+" in place.")
			}
			if spec.CompleteShow && spec.To.Layout != model.LayoutShow {
				for _, f := range spec.Shared {
					one.Files = append(one.Files, "Keep "+filepath.Join(spec.From.Path, f.Path)+" at "+filepath.Join(spec.From.Path, filing.SavedPath(asFiled(f))))
				}
			}
			if spec.CompleteShow && spec.OldFolder != "" && spec.Folder != spec.OldFolder {
				one.Files = append(one.Files, "Change the show folder from "+spec.OldFolder+" to "+spec.Folder)
			}
			target := strings.ToLower(one.To)
			if previous, ok := targets[target]; ok {
				clashes[item.ID] = true
				clashes[previous] = true
				blocked[place] = true
				blocked[group[previous]] = true
			}
			targets[target] = item.ID
			b, e := json.Marshal(spec)
			if e != nil {
				return plan, e
			}
			plan.work = append(plan.work, store.MoveWork{ID: item.ID, Source: spec.From.ID, Target: spec.To.ID, Title: item.Media.Title, Plan: b})
		}
		if one.Why != "" || one.To != "" {
			plan.Videos = append(plan.Videos, one)
		}
		if err = enc.Encode([]any{one, spec}); err != nil {
			return plan, err
		}
	}
	// A new show folder is offered only if every episode can go with it.
	for i, v := range plan.Videos {
		place := group[v.ID]
		if v.Why != "" {
			continue
		}
		if clashes[v.ID] {
			plan.Videos[i].Why = "Two videos would have this name."
		} else if rename[place] && blocked[place] {
			plan.Videos[i].Why = "The show folder needs every episode to move."
		} else {
			continue
		}
		plan.Videos[i].To = ""
	}
	plan.work = slices.DeleteFunc(plan.work, func(w store.MoveWork) bool {
		place := group[w.ID]
		return clashes[w.ID] || rename[place] && blocked[place]
	})
	if err = enc.Encode(plan.Videos); err != nil {
		return plan, err
	}
	plan.Token = fmt.Sprintf("%x", hash.Sum(nil))
	return plan, nil
}

func (q *Queue) planMoveVideo(ctx context.Context, item store.Item, p *moveSpec, whole bool, folders map[store.ShowPlace]string) error {
	var err error
	p.Files, err = q.Store.ListFiles(ctx, item.ID)
	if err != nil {
		return err
	}
	if item.State == model.ItemWanted && len(p.Files) > 0 {
		return errors.New("this video still has files from an earlier download")
	}
	if pending, e := q.Store.PendingRename(ctx, item.ID); e != nil {
		return e
	} else if pending {
		return errors.New("this video has an unfinished move")
	}
	if err = q.canMove(ctx, item.ID); err != nil {
		return err
	}
	listing, err := q.listingOf(ctx, item)
	if err != nil {
		return err
	}
	req := filing.Request{Library: p.To, Media: item.Media, AddedAt: item.CreatedAt, Playlist: listing, Season: item.Season, Episode: item.Episode}
	newShow := false
	if p.To.Layout == model.LayoutShow {
		p.Key = cmp.Or(item.SeriesKey, req.SeriesKey())
		p.SiteNumbers = usesSiteNumbers(listing)
		if req.Episode == 0 {
			req.Season, req.Episode = p.Season, p.Episode
		}
		p.Season, p.Episode = req.Season, req.Episode
		req.ShowFolder, err = q.Store.PreviewShowFolder(ctx, p.To.ID, p.Key, req.ShowFolders())
		if err != nil {
			return err
		}
		if req.ShowFolder == "" {
			return filing.ErrCollision
		}
		if whole && p.From.ID == p.To.ID {
			p.OldFolder = req.ShowFolder
			req.ShowFolder, err = q.Store.RenamedFolder(ctx, p.To.ID, p.Key, req.ShowFolders())
			if err != nil {
				return err
			}
		}
		dest := store.ShowPlace{LibraryID: p.To.ID, SeriesKey: p.Key}
		newShow = folders[dest] == "" && p.From.ID != p.To.ID && (!whole || p.From.Layout != model.LayoutShow)
		p.Folder = cmp.Or(folders[dest], req.ShowFolder)
		req.ShowFolder = p.Folder
		folders[dest] = p.Folder
	}
	if p.CompleteShow {
		p.Key = item.SeriesKey
		p.Shared, err = q.Store.ListShowFiles(ctx, store.ShowPlace{LibraryID: p.From.ID, SeriesKey: p.Key})
		if err != nil {
			return err
		}
	}
	if p.To.Layout != model.LayoutShow {
		p.Shared = slices.DeleteFunc(p.Shared, func(f store.File) bool {
			if f.IsUnsure || f.Found || !q.moveDisk.CanSaveEarlier(p.From, asFiled(f)) {
				p.Stay = append(p.Stay, f)
				return true
			}
			return false
		})
	}
	var files []filing.File
	for i, f := range slices.Concat(p.Files, p.Shared) {
		if f.LibraryID != p.From.ID || f.IsUnsure || f.Found {
			return fmt.Errorf("dlish cannot confirm it wrote %s", f.Path)
		}
		if err = q.unshared(ctx, p.From, f, filing.Place{}); err != nil {
			return err
		}
		file := asFiled(f)
		file.Shared = i >= len(p.Files)
		if !file.Shared || p.To.Layout == model.LayoutShow {
			files = append(files, file)
		}
	}
	req.CompleteFolder = p.CompleteShow
	p.Transfers, err = q.moveDisk.RefilePlan(p.From, req, files, newShow)
	return err
}

func (q *Queue) unshared(ctx context.Context, lib model.Library, f store.File, copied filing.Place) error {
	others, err := q.Store.FileAliases(ctx, f)
	if err != nil {
		return err
	}
	if len(others) == 0 {
		return nil
	}
	places, err := q.placesOf(ctx, others, nil)
	if err != nil {
		return err
	}
	// Linked or nested library roots can give one directory entry two paths.
	// Different leaf names need positive evidence of a hard link. Otherwise
	// two episodes with equal-sized sidecars filed together block each other.
	var aliases, different []filing.Place
	for _, other := range places {
		if other.Library.ID == copied.Library.ID && other.Path == copied.Path {
			// We published this copy exclusively. RemoveOriginal checks the
			// pair again in case the library roots now point to the same place.
			continue
		}
		if strings.EqualFold(path.Base(f.Path), path.Base(other.Path)) {
			aliases = append(aliases, other)
		} else {
			different = append(different, other)
		}
	}
	source := filing.Place{Library: lib, Path: f.Path}
	same, err := q.sameFile.MayBeAny(source, aliases)
	if !same && err == nil && len(different) > 0 {
		same, err = q.sameFile.IsAny(source, different)
	}
	if same {
		return fmt.Errorf("%s is in use under another name", f.Path)
	}
	return err
}

func (q *Queue) StartMove(ctx context.Context, s MoveScope, token string) error {
	plan, err := q.PlanMove(ctx, s)
	if err != nil {
		return err
	}
	if token == "" || plan.Token != token || len(plan.work) == 0 {
		return ErrNotAgreed
	}
	return q.Store.BeginMove(ctx, plan.work)
}

// Separate libraries can make progress even if one mount stops responding.
// A pair of libraries has at most one move in flight at a time.
func (q *Queue) keepMoving(ctx context.Context) {
	active := map[int64]bool{}
	done := make(chan store.MoveWork)
	for ctx.Err() == nil {
		_ = q.Store.RetryMoves(ctx, false)
		rows, err := q.Store.ReadyMoves(ctx)
		if err == nil {
			for _, row := range rows {
				if active[row.Source] || active[row.Target] {
					continue
				}
				active[row.Source], active[row.Target] = true, true
				q.workers.Go(func() {
					work, err := q.Store.MoveBySeq(ctx, row.Seq)
					if err == nil {
						err = q.moveOne(ctx, work)
					}
					q.mu.Lock()
					q.moveProblem = ""
					if err != nil && !errors.Is(err, store.ErrNotFound) {
						q.moveProblem = Sentence(err)
					}
					q.mu.Unlock()
					q.Changes.Status()
					select {
					case done <- row:
					case <-ctx.Done():
					}
				})
			}
		}
		select {
		case <-ctx.Done():
			return
		case row := <-done:
			delete(active, row.Source)
			delete(active, row.Target)
		case <-time.After(time.Second):
		}
	}
}

func (q *Queue) moveOne(ctx context.Context, w store.MoveWork) (err error) {
	q.mu.Lock()
	if q.moving == nil {
		q.moving = map[int64]chan struct{}{}
	}
	if q.moving[w.ID] != nil {
		q.mu.Unlock()
		return store.ErrJobOpen
	}
	q.moving[w.ID] = make(chan struct{})
	q.mu.Unlock()
	defer func() { q.mu.Lock(); close(q.moving[w.ID]); delete(q.moving, w.ID); q.mu.Unlock() }()
	// Readers hold shelves across their missing-file check. Start cannot
	// slip between the two pending checks, even if the whole move rolls back.
	q.shelves.Lock()
	err = q.Store.StartMoveItem(ctx, w.Seq)
	q.shelves.Unlock()
	if err != nil {
		return err
	}
	var p moveSpec
	j := store.MoveJournal{Store: q.Store, Seq: w.Seq}
	defer func() {
		q.mu.Lock()
		delete(q.switching, w.ID)
		q.mu.Unlock()
		if err != nil && ctx.Err() == nil {
			latest, e := q.Store.MoveBySeq(ctx, w.Seq)
			if e != nil {
				return
			}
			if latest.Journal == nil {
				err = errors.Join(err, q.Store.FinishMove(ctx, w.Seq, Sentence(err)))
				return
			}
			reason := Sentence(err)
			if w.GiveUp {
				reason = "Waiting to restore the original names. " + reason
			}
			reason += "\n" + p.paths(latest.Journal, latest.Recorded)
			err = errors.Join(err, q.Store.DeferMove(ctx, w.Seq, reason))
		}
	}()
	if err = json.Unmarshal(w.Plan, &p); err != nil {
		return err
	}
	disk := q.moveDisk
	disk.Identity = q.sameFile
	disk.Recovering = w.Journal != nil
	var notes []string
	disk.Left = func(name string) { notes = append(notes, "Kept "+filepath.Join(p.To.Path, name)+".") }
	disk.BeforeMedia = func() error {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.viewers[w.ID] > 0 {
			return errPlaying
		}
		if q.switching == nil {
			q.switching = map[int64]bool{}
		}
		q.switching[w.ID] = true
		return nil
	}
	if !w.Recorded {
		if p.CompleteShow && w.Journal == nil {
			if e := q.Store.ShowReady(ctx, p.Key, w.ID, p.From.ID, p.To.ID, p.Folder); e != nil {
				if errors.Is(e, store.ErrJobOpen) {
					return q.Store.FinishMove(ctx, w.Seq, "Another episode stayed behind. Preview the whole show again.")
				}
				return e
			}
		}
		why := errors.New("stopped trying")
		if !w.GiveUp {
			why = q.publish(ctx, w, p, j, disk)
		}
		if why != nil {
			if ctx.Err() != nil {
				return why
			}
			// Re-read the commit phase before any rollback.
			latest, e := q.Store.MoveBySeq(ctx, w.Seq)
			if e != nil {
				return e
			}
			if latest.Recorded {
				return why
			}
			if latest.Journal != nil {
				// FinishRefile opens the destination first. Check the source
				// before it can clean up even a private probe there.
				cross := p.From.ID != p.To.ID
				if w.GiveUp && cross {
					e = filing.CheckMounted(p.From.Path)
				}
				if e == nil {
					e = disk.FinishRefile(ctx, p.From, p.To, p.Transfers, j, false)
				}
				if e != nil {
					// Until the switch, a cross-library copy has never moved
					// the original. A local rename may have only a private name.
					away := errors.Is(e, filing.ErrNotMounted)
					if w.GiveUp && (cross || !away && p.originalPresent()) {
						return q.Store.FinishMove(ctx, w.Seq, "Stopped trying. dlish will not clean up remaining whole or partial copies.\n"+p.paths(latest.Journal, false))
					}
					if w.GiveUp {
						return e
					}
					return errors.Join(why, e)
				}
			}
			message := Sentence(why)
			if errors.Is(why, errPlaying) {
				message = "This video is playing. Nothing moved. Preview again when playback ends."
			}
			if w.GiveUp {
				message += "\n" + p.paths(nil, false)
			}
			return q.Store.FinishMove(ctx, w.Seq, strings.TrimSpace(message+" "+strings.Join(notes, " ")))
		}
		q.mu.Lock()
		delete(q.switching, w.ID)
		q.mu.Unlock()
		q.crashAt("move recorded")
	}
	if err = disk.FinishRefile(ctx, p.From, p.To, p.Transfers, j, true); err != nil {
		return err
	}
	for _, f := range slices.Concat(p.Files, p.Shared) {
		i := slices.IndexFunc(p.Transfers, func(t filing.Transfer) bool { return t.Source.Path == f.Path })
		var cleanup error
		switch {
		case i < 0 && p.To.Layout != model.LayoutShow && slices.Contains(p.Shared, f):
			cleanup = disk.SaveEarlier(p.From, asFiled(f), filing.SavedPath(asFiled(f)))
		case i < 0:
			return errors.New("the original is missing from the move plan")
		case p.From.ID == p.To.ID:
		case p.Transfers[i].Backup != "":
			cleanup = disk.SaveEarlier(p.From, asFiled(f), p.Transfers[i].Backup)
		default:
			transfer := p.Transfers[i]
			cleanup = q.unshared(ctx, p.From, f, filing.Place{Library: p.To, Path: transfer.To})
			if cleanup == nil {
				cleanup = disk.RemoveOriginal(ctx, p.From, p.To, transfer, j, q.crashAt)
			}
		}
		if cleanup != nil {
			if f.Kind == string(filing.FileMedia) || errors.Is(cleanup, filing.ErrNotMounted) {
				return cleanup
			}
			saved, e := j.Load(ctx)
			if e != nil {
				return e
			}
			notes = append(notes, "Left a sidecar alone. "+Sentence(cleanup)+" "+p.paths(saved, true))
		}
		q.prune(ctx, p.From, f.Path)
		q.crashAt("move removed")
	}
	if err = disk.FinishRefile(ctx, p.From, p.To, p.Transfers, j, true); err != nil {
		return err
	}
	q.Changes.Reload()
	return q.Store.FinishMove(ctx, w.Seq, "moved", notes...)
}

func (p moveSpec) originalPresent() bool {
	if filing.CheckMounted(p.From.Path) != nil {
		return false
	}
	for _, t := range p.Transfers {
		if t.Source.Kind == filing.FileMedia {
			f, err := filing.OpenFiled(p.From, t.Source.Path)
			if err != nil {
				return false
			}
			defer func() { _ = f.Close() }()
			info, err := f.Stat()
			return err == nil && info.Mode().IsRegular() && info.Size() == t.Source.Size
		}
	}
	return false
}

// Use the durable cursor, since either library may be offline. Only a
// pending rename can have both ends in doubt.
func (p moveSpec) paths(saved []byte, recorded bool) string {
	var j struct {
		Moves         []filing.Move
		Step          int
		Pending, Undo bool
	}
	_ = json.Unmarshal(saved, &j)
	if len(p.Transfers) == 0 {
		return ""
	}
	video := p.Transfers[len(p.Transfers)-1]
	record := filepath.Join(p.From.Path, video.Source.Path)
	if recorded {
		record = filepath.Join(p.To.Path, video.To)
	}
	var names []string
	add := func(lib model.Library, name string) {
		full := filepath.Join(lib.Path, name)
		if name != "" && full != record && !slices.Contains(names, full) {
			names = append(names, full)
		}
	}
	for i, m := range j.Moves {
		if m.Index < 0 || m.Index >= len(p.Transfers) {
			continue
		}
		t := p.Transfers[m.Index]
		if recorded {
			switch {
			case m.Removed:
				continue
			case m.Retired:
				add(p.From, m.Retire)
			case m.Retire != "":
				add(p.From, t.Source.Path)
			case t.Backup != "":
				if p.From.ID != p.To.ID {
					add(p.From, t.Source.Path)
				}
				add(p.From, t.Backup)
			}
			continue
		}
		pending := j.Pending && (i == j.Step && !j.Undo || i == j.Step-1 && j.Undo)
		if (i < j.Step || pending) && (!m.Temporary || t.Backup != "" || i+1 >= j.Step) {
			add(p.To, m.To)
		}
		if m.Copy && (pending || i == j.Step || j.Undo && i > j.Step && !m.Incomplete) {
			add(p.To, m.From)
		}
	}
	if recorded && p.To.Layout != model.LayoutShow {
		for _, f := range p.Shared {
			add(p.From, f.Path)
			add(p.From, filing.SavedPath(asFiled(f)))
		}
	}
	msg := "Video on record\n" + record
	if len(names) > 0 {
		msg += "\nOther files may remain here. Check that the video on record plays before deleting any of these.\n" + strings.Join(names, "\n")
	}
	return msg
}

func (q *Queue) publish(ctx context.Context, w store.MoveWork, p moveSpec, j store.MoveJournal, disk filing.MoveFS) error {
	if err := q.canMove(ctx, w.ID); err != nil {
		return err
	}
	current, err := q.Store.GetItem(ctx, w.ID)
	if err != nil {
		return err
	}
	if current.Media.Extractor+":"+current.Media.ID != p.Identity || current.Route.LibraryID != p.From.ID {
		return errors.New("the video changed after the preview")
	}
	for _, lib := range []model.Library{p.From, p.To} {
		now, err := q.Store.GetLibrary(ctx, lib.ID)
		if err != nil {
			return err
		}
		if now != lib {
			return errors.New("the library changed after the preview")
		}
	}
	for _, file := range slices.Concat(p.Files, p.Shared) {
		if err := q.unshared(ctx, p.From, file, filing.Place{}); err != nil {
			return err
		}
	}
	_, err = disk.Refile(ctx, p.From, p.To, p.Transfers, q.noteFolders(ctx, p.To, j), q.crashAt)
	if err != nil {
		return err
	}
	q.crashAt("move filed")
	files, err := disk.VerifyTransfer(ctx, p.From, p.To, p.Transfers, j)
	if err != nil {
		return err
	}
	r := store.Replacement{Work: w, Before: p.Files, OldShared: p.Shared, Route: p.Route, Key: p.Key, Folder: p.Folder, OldFolder: p.OldFolder, Season: p.Season, Episode: p.Episode, SiteNumbers: p.SiteNumbers}
	if p.OldFolder != "" && p.Folder != p.OldFolder && !p.CompleteShow {
		// Until the last episode is safe, new downloads still use the old folder.
		r.Folder = ""
	}
	for i, file := range files {
		f := store.File{LibraryID: p.To.ID, Kind: string(file.Kind), Path: file.Path, Size: file.Size, ModifiedAt: file.ModifiedAt}
		for _, old := range p.Files {
			if old.Path == p.Transfers[i].Source.Path {
				f.ProfileID = old.ProfileID
			}
		}
		if file.Shared {
			r.Shared = append(r.Shared, f)
		} else {
			r.After = append(r.After, f)
		}
	}
	if err := q.canMove(ctx, w.ID); err != nil {
		return err
	}
	if err = disk.BeforeMedia(); err != nil {
		return err
	}
	q.shelves.Lock()
	defer q.shelves.Unlock()
	for _, lib := range []model.Library{p.From, p.To} {
		now, err := q.Store.GetLibrary(ctx, lib.ID)
		if err != nil {
			return err
		}
		if now != lib {
			return errors.New("the library changed during the move")
		}
	}
	if err := q.canMove(ctx, w.ID); err != nil {
		return err
	}
	return q.Store.RecordMove(ctx, r)
}

func (q *Queue) MoveProblem() string { q.mu.Lock(); defer q.mu.Unlock(); return q.moveProblem }

type folderJournal struct {
	filing.Journal
	note func(string, string) error
}

func (j folderJournal) MadeFolder(name, identity string) error { return j.note(name, identity) }
func (q *Queue) noteFolders(ctx context.Context, library model.Library, j filing.Journal) folderJournal {
	return folderJournal{j, func(name, identity string) error { return q.Store.MadeFolder(ctx, library.ID, name, identity) }}
}

func (q *Queue) prune(ctx context.Context, lib model.Library, name string) {
	for folder := path.Dir(name); folder != "."; folder = path.Dir(folder) {
		identity, err := q.Store.FolderIdentity(ctx, lib.ID, folder)
		if err != nil || !filing.Prune(lib, folder, identity) {
			return
		}
		_ = q.Store.ForgetFolder(ctx, lib.ID, folder, identity)
	}
}
