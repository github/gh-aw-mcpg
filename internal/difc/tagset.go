package difc

import (
	"sync"

	"github.com/github/gh-aw-mcpg/internal/logger"
	"github.com/github/gh-aw-mcpg/internal/util"
)

var logTagSet = logger.ForFile()

// tagSet is an unexported concurrent set of Tags backed by a map and a RWMutex.
// It provides the common concurrent mutation and read operations shared by Label
// and Capabilities, eliminating duplicated locking logic across both types.
type tagSet struct {
	tags map[Tag]struct{}
	mu   sync.RWMutex
}

// newTagSet creates and initialises an empty tagSet.
func newTagSet() tagSet {
	return tagSet{tags: make(map[Tag]struct{})}
}

func (ts *tagSet) add(tag Tag) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.tags[tag] = struct{}{}
}

func (ts *tagSet) addAll(tags []Tag) {
	logTagSet.Printf("addAll: count=%d", len(tags))
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for _, tag := range tags {
		ts.tags[tag] = struct{}{}
	}
}

func (ts *tagSet) remove(tag Tag) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	delete(ts.tags, tag)
}

func (ts *tagSet) removeAll(tags []Tag) {
	logTagSet.Printf("removeAll: count=%d", len(tags))
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for _, tag := range tags {
		delete(ts.tags, tag)
	}
}

func (ts *tagSet) contains(tag Tag) bool {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	_, ok := ts.tags[tag]
	return ok
}

func (ts *tagSet) getAll() []Tag {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	return util.MapKeysSnapshot(ts.tags)
}

func (ts *tagSet) clear() {
	logTagSet.Print("clear: removing all tags")
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.tags = make(map[Tag]struct{})
}

func (ts *tagSet) count() int {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	return len(ts.tags)
}

func (ts *tagSet) isEmpty() bool {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	return len(ts.tags) == 0
}
