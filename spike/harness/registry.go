package harness

import "sync"

var (
	registryMu sync.Mutex
	registry   = map[string]func() Engine{}
)

// Register adds a constructor for an Engine under name, typically called
// from an init() in a package that implements one. A later Register call
// for the same name replaces the earlier constructor.
func Register(name string, ctor func() Engine) {
	registryMu.Lock()
	defer registryMu.Unlock()
	registry[name] = ctor
}

// Lookup constructs a fresh Engine for name, returning ok=false when no
// constructor has been registered under that name.
func Lookup(name string) (Engine, bool) {
	registryMu.Lock()
	ctor, ok := registry[name]
	registryMu.Unlock()
	if !ok {
		return nil, false
	}
	return ctor(), true
}
