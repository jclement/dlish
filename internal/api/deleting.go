// Deleting whole shows and many videos at once: first the question, then the answer.
//
// The page sends back every video that the question named. If deleting would do anything else by then, the answer
// is a refusal with a fresh question, as with the limits of a subscription.
package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jclement/dlish/internal/queue"
	"github.com/jclement/dlish/internal/store"
)

const (
	// mostDeleted is how many videos, subscriptions and shows one request may name.
	mostDeleted = 20_000
	// planLimit is how long it may take to look at every file. A network share can need a while for thousands.
	planLimit = 5 * time.Minute
)

func (s *Server) postDeletePreview(w http.ResponseWriter, r *http.Request) (any, error) {
	wanted, err := decode[DeleteScope](r)
	if err != nil {
		return nil, err
	}
	scope, err := s.readScope(r.Context(), wanted)
	if err != nil {
		return nil, err
	}
	setDeadlines(w, planLimit)
	return s.planDeletion(r.Context(), scope)
}

func (s *Server) postDeletion(w http.ResponseWriter, r *http.Request) (any, error) {
	wanted, err := decode[DeleteRequest](r)
	if err != nil {
		return nil, err
	}
	scope, err := s.readScope(r.Context(), wanted.Scope)
	if err != nil {
		return nil, err
	}
	setDeadlines(w, planLimit) // a refusal looks at every file again
	agreed := queue.Agreement{Goes: asShown(wanted.Agreed.Goes), Ticked: asShown(wanted.Agreed.Ticked), Stays: asShown(wanted.Agreed.Stays)}
	// Once begun it is finished, even if the browser leaves.
	err = s.Queue.StartDeletion(context.WithoutCancel(r.Context()), scope, agreed)
	if !errors.Is(err, queue.ErrNotAgreed) {
		return s.thenStatus(r.Context(), err)
	}
	plan, err := s.planDeletion(r.Context(), scope)
	if err != nil {
		return nil, err
	}
	return nil, &failure{http.StatusConflict, Error{Code: codeConflict, Delete: &plan,
		Message: "Something has changed since you were asked. Nothing was deleted. Look at the list again and choose."}}
}

func asShown(videos []ShownVideo) []queue.Shown {
	shown := make([]queue.Shown, len(videos))
	for i, video := range videos {
		shown[i] = queue.Shown(video)
	}
	return shown
}

// postDeletionStop keeps every video whose turn has not come.
func (s *Server) postDeletionStop(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.thenStatus(r.Context(), s.Queue.StopDeletion(context.WithoutCancel(r.Context())))
}

// deleteDeletion takes the report on the last deletion off the screen.
func (s *Server) deleteDeletion(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.thenStatus(r.Context(), s.Queue.ForgetDeletion(r.Context()))
}

// readScope checks what a request names.
func (s *Server) readScope(ctx context.Context, wanted DeleteScope) (store.Scope, error) {
	count := len(wanted.ItemIDs) + len(wanted.SubscriptionIDs) + len(wanted.Shows)
	if count == 0 || count > mostDeleted {
		return store.Scope{}, invalid(fmt.Sprintf("Choose between 1 and %d videos or shows to delete.", mostDeleted))
	}
	scope := store.Scope{Items: wanted.ItemIDs, Shows: wanted.SubscriptionIDs}
	for _, id := range wanted.SubscriptionIDs {
		if _, err := s.subscribed(ctx, id); err != nil {
			return scope, err
		}
	}
	for _, show := range wanted.Shows {
		if show.Key == "" {
			return scope, invalid("Name the show to delete.")
		}
		scope.Places = append(scope.Places, store.ShowPlace{LibraryID: show.LibraryID, SeriesKey: show.Key})
	}
	return scope, nil
}

// ---- Showing ----

func (s *Server) planDeletion(ctx context.Context, scope store.Scope) (DeletePlan, error) {
	plan, err := s.Queue.PlanDeletion(ctx, scope)
	if err != nil {
		return DeletePlan{}, err
	}
	shown := DeletePlan{Goes: plannedVideos(plan.Goes), Choose: plannedVideos(plan.Choose), Stays: []PlannedVideo{},
		LeftFiles: orEmpty(plan.LeftFiles), ShowFiles: []ShowFile{}, Subscriptions: []string{}, IsUnsure: plan.IsUnsure}
	for _, video := range shown.Goes {
		shown.SizeBytes += video.SizeBytes
	}
	for _, video := range plan.Stays {
		one := plannedVideo(video.Candidate)
		one.Why = string(video.Why)
		shown.Stays = append(shown.Stays, one)
	}
	for _, file := range plan.ShowFiles {
		shown.ShowFiles = append(shown.ShowFiles, ShowFile{Path: file.Path, Goes: file.Goes})
	}
	for _, show := range plan.Shows {
		if show.Subscribed {
			shown.Subscriptions = append(shown.Subscriptions, cmp.Or(show.Listing.Title, show.Listing.URL))
		}
	}
	return shown, nil
}

func plannedVideos(videos []queue.DoomedVideo) []PlannedVideo {
	shown := make([]PlannedVideo, len(videos))
	for i, video := range videos {
		shown[i] = plannedVideo(video.Candidate)
		shown[i].HasFiles = video.HasFiles
	}
	return shown
}

func plannedVideo(video store.Candidate) PlannedVideo {
	shown := PlannedVideo{ItemID: video.ItemID, Key: video.Key, Title: video.Title, SizeBytes: video.Bytes, IsWaiting: video.IsQueued,
		WantedBy: orEmpty(video.WantedBy), IsAsked: video.IsAsked, Archived: video.Archived}
	if !video.PublishedAt.IsZero() {
		shown.PublishedAt = &video.PublishedAt
	}
	return shown
}

// deleting is what Status says about deleting, or nil if there is nothing to say.
func (s *Server) deleting(ctx context.Context) (*Deleting, error) {
	deletion, problem, err := s.Queue.Deletion(ctx)
	if err != nil || deletion.Total == 0 {
		return nil, err
	}
	ended, err := s.Store.EndedShows(ctx)
	return &Deleting{Total: deletion.Total, Waiting: deletion.Waiting, Kept: deletion.Kept, Unseen: deletion.Unseen,
		Listed: deletion.Listed, Stopped: deletion.Stopped, Stuck: deletion.Stuck, Unsubscribed: orEmpty(ended), Problem: problem}, err
}
