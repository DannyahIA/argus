package main

// Store is a tiny in-memory store. It has no test file on purpose,
// so Argus flags the package as untested.
type Store struct {
	items map[string]string
}

// NewStore returns an empty Store.
func NewStore() *Store {
	return &Store{items: map[string]string{}}
}

// Set stores a value.
func (s *Store) Set(key, value string) {
	s.items[key] = value
}

// Get returns a value and whether it was present.
func (s *Store) Get(key string) (string, bool) {
	v, ok := s.items[key]
	return v, ok
}
