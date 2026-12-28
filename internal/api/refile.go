package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jclement/dlish/internal/queue"
	"github.com/jclement/dlish/internal/store"
)

func (s *Server) moveScope(ctx context.Context, w MoveScope) (queue.MoveScope, error) {
	scope := queue.MoveScope{Library: w.LibraryID, Target: w.Target, Rules: w.Rules}
	if (w.LibraryID == 0) == (w.Selection == nil) || w.Target != 0 && w.Rules {
		return scope, invalid("Choose one selection and one destination.")
	}
	for _, id := range []int64{w.LibraryID, w.Target} {
		if id != 0 {
			if _, err := s.Store.GetLibrary(ctx, id); err != nil {
				return scope, err
			}
		}
	}
	if w.Selection != nil {
		selected := w.Selection
		count := len(selected.ItemIDs) + len(selected.Shows) + len(selected.SubscriptionIDs)
		if count == 0 || count > mostDeleted {
			return scope, invalid("Choose between 1 and 20,000 videos or shows to move.")
		}
		scope.Items, scope.Subscriptions = selected.ItemIDs, selected.SubscriptionIDs
		for _, show := range selected.Shows {
			if show.Key == "" || show.LibraryID <= 0 {
				return scope, invalid("Name the show and its library.")
			}
			scope.Places = append(scope.Places, store.ShowPlace{LibraryID: show.LibraryID, SeriesKey: show.Key})
		}
		for _, id := range scope.Subscriptions {
			if _, err := s.subscribed(ctx, id); err != nil {
				return scope, err
			}
		}
	}
	return scope, nil
}

func (s *Server) showMove(ctx context.Context, scope queue.MoveScope) (MovePlan, error) {
	plan, err := s.Queue.PlanMove(ctx, scope)
	result := MovePlan{Stay: plan.Stay, Token: plan.Token, Videos: []MoveVideo{}}
	for _, v := range plan.Videos {
		result.Videos = append(result.Videos, MoveVideo(v))
	}
	return result, err
}

func (s *Server) postMovePreview(w http.ResponseWriter, r *http.Request) (any, error) {
	req, err := decode[MoveScope](r)
	if err != nil {
		return nil, err
	}
	scope, err := s.moveScope(r.Context(), req)
	if err != nil {
		return nil, err
	}
	setDeadlines(w, planLimit)
	return s.showMove(r.Context(), scope)
}

func (s *Server) postMove(w http.ResponseWriter, r *http.Request) (any, error) {
	req, err := decode[MoveRequest](r)
	if err != nil {
		return nil, err
	}
	scope, err := s.moveScope(r.Context(), req.Scope)
	if err != nil {
		return nil, err
	}
	setDeadlines(w, planLimit)
	err = s.Queue.StartMove(r.Context(), scope, req.Token)
	if errors.Is(err, queue.ErrNotAgreed) {
		plan, err := s.showMove(r.Context(), scope)
		if err != nil {
			return nil, err
		}
		return nil, &failure{http.StatusConflict, Error{Code: codeConflict, Move: &plan, Message: "The list changed. Nothing moved. Check the new list before agreeing."}}
	}
	if errors.Is(err, store.ErrJobOpen) {
		return nil, conflict("A move is already in progress.")
	}
	s.Queue.Changes.Status()
	return s.thenStatus(r.Context(), err)
}

func (s *Server) stopMove(_ http.ResponseWriter, r *http.Request) (any, error) {
	err := s.Store.StopMove(r.Context())
	s.Queue.Changes.Status()
	return s.thenStatus(r.Context(), err)
}

func (s *Server) forgetMove(_ http.ResponseWriter, r *http.Request) (any, error) {
	err := s.Store.ForgetMove(r.Context())
	s.Queue.Changes.Status()
	return s.thenStatus(r.Context(), err)
}

func (s *Server) retryMoves(_ http.ResponseWriter, r *http.Request) (any, error) {
	err := s.Store.RetryMoves(r.Context(), true)
	s.Queue.Changes.Status()
	return s.thenStatus(r.Context(), err)
}

func (s *Server) giveUpMoves(_ http.ResponseWriter, r *http.Request) (any, error) {
	err := s.Store.GiveUpMoves(r.Context())
	s.Queue.Changes.Status()
	return s.thenStatus(r.Context(), err)
}
