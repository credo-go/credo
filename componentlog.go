package credo

import (
	"log/slog"
	"sync"
)

// componentLoggers derives the logger of each unit the App calls once: the
// App's logger with component=<name>. A readiness probe calls Ready on every
// owner, a worker's runs share its start context, and the teardown calls each
// unit, so the With is paid once per unit, not per call.
type componentLoggers struct {
	base *slog.Logger
	m    sync.Map // name → *slog.Logger
}

// get returns the logger of the unit name.
func (c *componentLoggers) get(name string) *slog.Logger {
	if l, ok := c.m.Load(name); ok {
		return l.(*slog.Logger)
	}
	l, _ := c.m.LoadOrStore(name, c.base.With("component", name))
	return l.(*slog.Logger)
}
