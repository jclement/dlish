package queue

import "sync"

// Changes tells one listener what to look at again. It never blocks the queue: news about the same
// item piles up into one entry until the listener takes it.
type Changes struct {
	mu     sync.Mutex
	items  map[int64]bool
	status bool
	shows  bool
	setup  bool
	reload bool
	signal chan struct{}
}

func newChanges() *Changes {
	return &Changes{items: map[int64]bool{}, signal: make(chan struct{}, 1)}
}

// Item records that an item, its job or its progress changed.
func (c *Changes) Item(id int64) {
	c.mu.Lock()
	c.items[id] = true
	c.mu.Unlock()
	c.ring()
}

// Status records that something about dlish as a whole changed.
func (c *Changes) Status() {
	c.mu.Lock()
	c.status = true
	c.mu.Unlock()
	c.ring()
}

// Shows records that subscriptions changed.
func (c *Changes) Shows() {
	c.mu.Lock()
	c.shows = true
	c.mu.Unlock()
	c.ring()
}

// Setup records that something in the exported setup changed: a subscription, or a deleted video.
func (c *Changes) Setup() {
	c.mu.Lock()
	c.setup = true
	c.mu.Unlock()
	c.ring()
}

// Reload records a change that only reading everything again can show, such as an item that is gone.
func (c *Changes) Reload() {
	c.mu.Lock()
	c.reload = true
	c.mu.Unlock()
	c.ring()
}

func (c *Changes) ring() {
	select {
	case c.signal <- struct{}{}:
	default:
	}
}

// Ready is signalled when there is something to Take.
func (c *Changes) Ready() <-chan struct{} { return c.signal }

// Changed is what to look at again.
type Changed struct {
	Items                        []int64
	Status, Shows, Setup, Reload bool
}

// Take returns and forgets what changed since the last call.
func (c *Changes) Take() Changed {
	c.mu.Lock()
	defer c.mu.Unlock()
	taken := Changed{Status: c.status, Shows: c.shows, Setup: c.setup, Reload: c.reload}
	for id := range c.items {
		taken.Items = append(taken.Items, id)
	}
	clear(c.items)
	c.status, c.shows, c.setup, c.reload = false, false, false, false
	return taken
}
