package queue

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

// Random deleting, asking again, stopping, checking, downloading and restarting, compared with a simple model: the
// last one to say something about a video gets their way. No download runs for real, so that a round is quick.

const (
	wishRounds = 40
	wishSteps  = 60
	wishVideos = 6
)

// wished is what the model knows of one video.
type wished struct {
	isWanted bool // what was said last
	// withFiles is set if the last yes was to losing files.
	withFiles bool
	// isAway: its folder was moved elsewhere. isHidden: a link that leads out of the library is in its place.
	isAway, isHidden bool
	// isSpared: its files came back after a yes that did not name them.
	isSpared bool
}

type wishes struct {
	*world
	random *rand.Rand
	model  map[string]*wished
	log    []string
}

func TestLastWishWins(t *testing.T) {
	t.Parallel()
	for seed := range uint64(wishRounds) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			g := &wishes{world: newWorld(t), random: rand.New(rand.NewPCG(seed, 8)), model: map[string]*wished{}}
			g.asShows()
			for i := range wishVideos {
				g.model[fmt.Sprintf("v%d", i)] = &wished{}
			}
			g.listShow("films", true)
			for range wishSteps {
				g.step()
				g.judgeWanted() // now, as a later step can hide it
			}
			g.settle()
			g.judge()
			if t.Failed() {
				for _, line := range g.log {
					t.Log(line)
				}
			}
		})
	}
}

func (g *wishes) note(format string, args ...any) {
	g.log = append(g.log, fmt.Sprintf(format, args...))
}

func (g *wishes) step() {
	switch g.random.IntN(12) {
	case 0, 1:
		g.agree()
	case 2, 3, 4:
		g.deleteSome()
	case 5, 6, 7:
		g.download()
	case 8:
		g.trouble()
	case 9:
		g.note("restart")
		g.restart()
	case 10:
		g.note("the hourly round")
		g.must(g.queue.finishDeleting(g.t.Context()))
	default:
		g.say()
	}
}

// say is something that can happen at any moment, also in the middle of deleting one video.
func (g *wishes) say() {
	switch g.random.IntN(5) {
	case 0:
		g.ask()
	case 1:
		g.listShow("films", g.random.IntN(2) == 0)
	case 2:
		g.listShow("mix", g.random.IntN(2) == 0)
	case 3:
		g.check()
	default:
		g.stopDeleting()
	}
}

func (g *wishes) names() []string {
	var names []string
	for i := range wishVideos {
		names = append(names, fmt.Sprintf("v%d", i))
	}
	return names
}

func (g *wishes) some() []string {
	return slices.DeleteFunc(g.names(), func(string) bool { return g.random.IntN(2) == 0 })
}

func (g *wishes) find(name string) (store.Item, bool) {
	item, err := g.store.FindItem(g.t.Context(), "youtube", name)
	if errors.Is(err, store.ErrNotFound) {
		return item, false
	}
	g.must(err)
	return item, true
}

func (g *wishes) folder(name string) string { return filepath.Join(g.library.Path, name) }
func (g *wishes) away(name string) string   { return filepath.Join(g.dir, "away "+name) }

// ---- What people and shows say ----

func (g *wishes) ask() {
	name := g.names()[g.random.IntN(wishVideos)]
	media := model.Media{Extractor: "youtube", ID: name, Title: name, Site: "youtube.com", URL: "https://youtube.com/" + name}
	item, err := g.queue.Add(g.t.Context(), media, store.Route{LibraryID: g.library.ID, Reason: "test"}, 0, true)
	if err != nil && !isKnown(err) {
		g.t.Fatal(err)
	}
	g.note("ask for %s: %s, %v", name, item.State, err)
	g.model[name].isWanted = true
}

func entriesOf(names []string) (entries []model.ListingEntry) {
	for _, name := range names {
		entries = append(entries, model.ListingEntry{Extractor: "youtube", ID: name, Title: name, URL: "https://youtube.com/" + name})
	}
	return entries
}

// listed notes what adding a list says about its videos. One that was deleted or lost stays out unless asked for.
func (g *wishes) listed(names []string, again bool) {
	for _, name := range names {
		item, isThere := g.find(name)
		_, err := g.store.OpenJob(g.t.Context(), item.ID)
		if !isThere || again || item.State == model.ItemHave || err == nil {
			g.model[name].isWanted = true
		}
	}
}

func (g *wishes) listShow(id string, again bool) {
	names := g.names()
	if id == "mix" {
		names = g.some()
	}
	g.note("add %s with %v, again %t", id, names, again)
	g.listed(names, again)
	_, _, err := g.queue.AddShow(g.t.Context(), NewShow{Listing: model.Listing{Source: model.SourcePlaylist, Extractor: "youtube", ID: id,
		URL: "https://youtube.com/" + id, Site: "youtube.com", Title: id, Entries: entriesOf(names)},
		Pick: Pick{What: PickAll, Again: again}, Subscribe: true, Route: store.Route{LibraryID: g.library.ID, Reason: "test"}})
	var refused *Refusal
	if err != nil && !errors.As(err, &refused) {
		g.t.Fatal(err)
	}
}

// check finds videos in a list that it did not have before.
func (g *wishes) check() {
	shows, err := g.store.ListSubscriptions(g.t.Context())
	g.must(err)
	if len(shows) == 0 {
		return
	}
	show := shows[g.random.IntN(len(shows))]
	seen, err := g.store.SeenEntries(g.t.Context(), show.ID)
	g.must(err)
	var entries []store.Entry
	names := g.some()
	for _, entry := range entriesOf(names) {
		if one := (store.Entry{ListingEntry: entry, Wanted: true, JobSite: "youtube.com"}); !seen[one.Key()] {
			entries = append(entries, one)
		} else {
			names = slices.DeleteFunc(names, func(name string) bool { return name == entry.ID })
		}
	}
	g.note("a check of %s finds %v", show.Listing.Title, names)
	g.listed(names, false)
	_, err = g.store.RecordCheck(g.t.Context(), show.ID, store.Check{Entries: entries, Next: time.Now().Add(time.Hour)},
		func(store.Show) store.Route { return store.Route{LibraryID: g.library.ID} })
	g.must(err)
}

// agree reads a question and says yes, now and then to an old question.
func (g *wishes) agree() {
	var scope store.Scope
	if g.random.IntN(3) == 0 {
		shows, err := g.store.ListSubscriptions(g.t.Context())
		g.must(err)
		for _, show := range shows {
			scope.Shows = append(scope.Shows, show.ID)
		}
	} else {
		for _, name := range g.some() {
			if item, isThere := g.find(name); isThere {
				scope.Items = append(scope.Items, item.ID)
			}
		}
	}
	plan, err := g.queue.PlanDeletion(g.t.Context(), scope)
	if err != nil {
		if !isKnown(err) {
			g.t.Fatal(err)
		}
		return
	}
	agreed := yesTo(plan)
	if g.random.IntN(2) == 0 {
		agreed.Ticked, agreed.Stays = shownAs(plan.Choose), agreed.Stays[len(plan.Choose):]
	}
	if g.random.IntN(4) == 0 {
		g.say()
	}
	err = g.queue.StartDeletion(g.t.Context(), scope, agreed)
	g.note("yes to %+v and %+v: %v", agreed.Goes, agreed.Ticked, err)
	var refused *Refusal
	if errors.Is(err, ErrNotAgreed) || errors.As(err, &refused) {
		return
	}
	g.must(err)
	for _, one := range slices.Concat(agreed.Goes, agreed.Ticked) {
		video := g.model[one.Key[len("youtube "):]]
		video.isWanted, video.withFiles, video.isSpared = false, one.HasFiles, false
	}
}

func (g *wishes) stopDeleting() {
	g.note("stop")
	for name, video := range g.model {
		if item, isThere := g.find(name); isThere && item.State != model.ItemDeleted {
			isDoomed, err := g.store.IsDoomed(g.t.Context(), item.ID)
			g.must(err)
			video.isWanted = video.isWanted || isDoomed
		}
	}
	g.must(g.queue.StopDeletion(g.t.Context()))
}

// ---- What dlish does ----

var errCrash = errors.New("killed")

// deleteSome lets a round run until a random moment. Then someone says something, or dlish is killed.
func (g *wishes) deleteSome() {
	left, isKilled := g.random.IntN(8), g.random.IntN(3) == 0
	g.queue.crashAt = func(stage string) {
		if left--; left != 0 {
			return
		}
		if isKilled {
			g.note("killed when it had %s", stage)
			panic(errCrash)
		}
		g.note("when it had %s:", stage)
		g.say()
	}
	g.note("delete")
	func() {
		defer func() {
			if dead := recover(); dead != nil && dead != any(errCrash) {
				panic(dead)
			}
		}()
		_, err := g.queue.deleteAgreed(g.t.Context())
		g.must(err)
	}()
	if g.queue.crashAt = func(string) {}; isKilled && left <= 0 {
		g.restart()
	}
	g.noteKept()
}

// noteKept: a video whose files were not there as they should be stays, and is then no longer to be deleted.
func (g *wishes) noteKept() {
	for name, video := range g.model {
		if video.isWanted || !video.isAway && !video.isHidden && !video.isSpared {
			continue
		}
		if item, isThere := g.find(name); isThere && item.State != model.ItemDeleted {
			isDoomed, err := g.store.IsDoomed(g.t.Context(), item.ID)
			g.must(err)
			video.isWanted = !isDoomed
		}
	}
}

// download brings the next video in, as filing would.
func (g *wishes) download() bool {
	job, err := g.store.ClaimJob(g.t.Context(), time.Minute, "", store.Skip{})
	if errors.Is(err, store.ErrNoJob) {
		return false
	}
	g.must(err)
	item, err := g.store.GetItem(g.t.Context(), job.ItemID)
	g.must(err)
	name := item.Media.ID
	g.note("download %s", name)
	g.heal(name)
	video := g.model[name]
	video.isAway, video.isSpared = false, false
	g.must(os.RemoveAll(g.away(name)))
	g.must(os.MkdirAll(g.folder(name), 0o755))
	var files []store.File
	for _, kind := range []filing.FileKind{filing.FileMedia, filing.FileNFO} {
		file := filepath.Join(name, name+"."+string(kind))
		g.must(os.WriteFile(filepath.Join(g.library.Path, file), []byte(kind), 0o644))
		info, err := os.Stat(filepath.Join(g.library.Path, file))
		g.must(err)
		files = append(files, store.File{LibraryID: g.library.ID, Path: file, Kind: string(kind), Size: info.Size(), ModifiedAt: info.ModTime()})
	}
	g.must(g.store.CompleteJob(g.t.Context(), job, g.library.ID, files))
	return true
}

// ---- Files that come and go ----

func (g *wishes) trouble() {
	name := g.names()[g.random.IntN(wishVideos)]
	video := g.model[name]
	_, err := os.Lstat(g.folder(name))
	switch {
	case video.isHidden:
		g.heal(name)
	case video.isAway && errors.Is(err, os.ErrNotExist):
		g.note("%s comes back", name)
		g.must(os.Rename(g.away(name), g.folder(name)))
		video.isAway, video.isSpared = false, !video.isWanted && !video.withFiles
	case err == nil && !video.isAway:
		isHidden := g.random.IntN(2) == 0
		g.note("%s goes away, hidden %t", name, isHidden)
		g.must(os.Rename(g.folder(name), g.away(name)))
		if video.isAway, video.isHidden, video.isSpared = !isHidden, isHidden, false; isHidden {
			g.must(os.Symlink(g.away(name), g.folder(name)))
			return
		}
		if item, isThere := g.find(name); isThere && g.random.IntN(2) == 0 {
			_, err := g.queue.CheckStillThere(g.t.Context(), item)
			g.must(err)
		}
	}
}

func (g *wishes) heal(name string) {
	if !g.model[name].isHidden {
		return
	}
	g.note("%s is as before", name)
	g.model[name].isHidden = false
	g.must(os.Remove(g.folder(name)))
	g.must(os.Rename(g.away(name), g.folder(name)))
}

// ---- The end ----

// settle lets everything come to its end.
func (g *wishes) settle() {
	g.note("settle")
	g.restart()
	for range 2 {
		isWaiting, err := g.queue.deleteAgreed(g.t.Context())
		if g.must(err); isWaiting {
			g.t.Error("something holds up the deleting")
		}
		g.noteKept()
		for name := range g.model {
			g.heal(name)
		}
	}
	g.must(g.queue.finishDeleting(g.t.Context()))
	for g.download() {
	}
}

// judgeWanted: what is wanted is there or on its way at any time.
func (g *wishes) judgeWanted() {
	for name, video := range g.model {
		if item, _ := g.find(name); video.isWanted && item.State == model.ItemDeleted {
			g.note("%s is deleted, though it is wanted", name)
			g.t.Errorf("%s is deleted, though it is wanted", name)
		}
	}
}

func (g *wishes) judge() {
	for _, name := range g.names() {
		video := g.model[name]
		item, _ := g.find(name)
		_, err := os.Stat(filepath.Join(g.folder(name), name+"."+string(filing.FileMedia)))
		hasFile := err == nil
		switch {
		case video.isWanted && video.isAway:
			if item.State == model.ItemDeleted {
				g.t.Errorf("%s was wanted, and is deleted", name)
			}
		case video.isWanted && (item.State == model.ItemDeleted || !hasFile):
			g.t.Errorf("%s was wanted last, and is %s, with a file: %t", name, item.State, hasFile)
		case !video.isWanted && item.State != model.ItemDeleted:
			g.t.Errorf("%s was to go, and is %s", name, item.State)
		case !video.isWanted && hasFile != video.isSpared && !video.isAway:
			g.t.Errorf("%s was to go, spared %t, and its file is there: %t", name, video.isSpared, hasFile)
		}
	}
}
