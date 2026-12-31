package api

import (
	"errors"
	"net/http"

	"github.com/jclement/dlish/internal/store"
)

func (s *Server) getGroups(_ http.ResponseWriter, r *http.Request) (any, error) {
	library, err := libraryNumber(r.URL.Query())
	if err != nil {
		return nil, err
	}
	groups, err := s.Store.Groups(r.Context(), library)
	if err != nil {
		return nil, err
	}
	out := VideoGroups{Groups: []VideoGroup{}, Ungrouped: VideoGroup(groups.Ungrouped), Archive: VideoGroup(groups.Archive)}
	for _, g := range groups.Groups {
		out.Groups = append(out.Groups, VideoGroup(g))
	}
	return out, nil
}

func (s *Server) saveGroup(_ http.ResponseWriter, r *http.Request) (any, error) {
	group, err := decode[VideoGroup](r)
	if err != nil {
		return nil, err
	}
	var id int64
	if r.Method == http.MethodPut {
		id, err = pathID(r)
		if err != nil {
			return nil, err
		}
	}
	id, err = s.Store.SaveGroup(r.Context(), id, group.Name)
	if errors.Is(err, store.ErrSort) {
		return nil, invalid("Give the group a name of up to 60 characters.")
	}
	if err != nil {
		return nil, err
	}
	s.Queue.Changes.Reload()
	groups, err := s.Store.Groups(r.Context(), 0)
	if err != nil {
		return nil, err
	}
	for _, g := range groups.Groups {
		if g.ID == id {
			return VideoGroup(g), nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Server) orderGroups(w http.ResponseWriter, r *http.Request) (any, error) {
	order, err := decode[RuleOrder](r)
	if err != nil {
		return nil, err
	}
	if err = s.Store.OrderGroups(r.Context(), order.IDs); err != nil {
		return nil, err
	}
	s.Queue.Changes.Reload()
	return s.getGroups(w, r)
}

func (s *Server) deleteGroup(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	if err = s.Store.DeleteGroup(r.Context(), id); err != nil {
		return nil, err
	}
	s.Queue.Changes.Reload()
	return nil, nil
}

func (s *Server) sortWatch(_ http.ResponseWriter, r *http.Request) (any, error) {
	req, err := decode[SortRequest](r)
	if err != nil {
		return nil, err
	}
	c := store.SortChange{GroupID: req.GroupID, Archived: req.Archived, Watched: req.Watched}
	if req.Scope != nil {
		if len(req.Scope.SubscriptionIDs) > 0 || len(req.Restore) > 0 {
			return nil, invalid("Choose only videos and shows on Watch.")
		}
		c.ItemIDs = req.Scope.ItemIDs
		for _, show := range req.Scope.Shows {
			c.Shows = append(c.Shows, store.ShowPlace{LibraryID: show.LibraryID, SeriesKey: show.Key})
		}
	}
	for _, one := range req.Restore {
		c.Restore = append(c.Restore, store.SortState(one))
	}
	old, err := s.Store.Sort(r.Context(), c)
	if errors.Is(err, store.ErrSort) {
		return nil, invalid("Choose videos or shows and a change to make.")
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("A video, show or group is no longer here. Nothing changed.")
	}
	if err != nil {
		return nil, err
	}
	var undo SortRequest
	for _, one := range old {
		undo.Restore = append(undo.Restore, SortState(one))
	}
	s.Queue.Changes.Reload()
	return undo, nil
}
