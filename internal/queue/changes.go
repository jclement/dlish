package queue

import "sync"

// Changes tells one listener what to look at again. It never blocks the queue: news about the same
// item piles up into one entry until the listener takes it.
type Changes struct {
	mu     sync.Mutex
	items  map[int64]bool
	status bool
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

func (c *Changes) ring() {
	select {
	case c.signal <- struct{}{}:
	default:
	}
}

// Ready is signalled when there is something to Take.
func (c *Changes) Ready() <-chan struct{} { return c.signal }

// Take returns and forgets what changed since the last call.
func (c *Changes) Take() (items []int64, status bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range c.items {
		items = append(items, id)
	}
	status = c.status
	clear(c.items)
	c.status = false
	return items, status
}
