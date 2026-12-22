# PostgreSQL Listener Specification

**Status:** Implemented (beta) **Package:** `store/pglisten/`, a module of its own **ADR:** [ADR-015](../adr/015-data-access.md#a-listener-for-postgresql-notifications) **Guide:** [Caching guide](../guides/caching.md#invalidation-across-replicas)

This spec owns `pglisten.Listener`, a component that receives PostgreSQL notifications.

## API

```go
func New(dsn string, cfg ...Config) (*Listener, error)

type Handler func(ctx context.Context, payload string) error

func (l *Listener) Handle(channel string, h Handler)
func (l *Listener) OnListening(fn func(ctx context.Context) error)
```

`New` parses the DSN, in the URL or the `key=value` form, and opens nothing; it returns the error of a DSN that does not parse, without its password. More than one config and a negative `HandlerTimeout` panic.

`Handle` registers the one handler of a channel. The name reaches the server quoted, so upper-case letters and any other character stay as they are. It panics for a nil handler, a name that is empty, longer than 63 bytes or holds a NUL, a channel that has a handler, and a listener that was started or shut down. `OnListening` adds a callback, and panics for a nil one and in the same states.

| `Config` field | Default | Meaning |
| --- | --- | --- |
| `OptionalStart` | off | A first connection that fails is logged, and the start goes on |
| `UnreadyWhenDisconnected` | off | `Ready` returns an error while the listener is not listening |
| `HandlerTimeout` | 30 s (`DefaultHandlerTimeout`) | The time limit of one handler call and one callback, reached through the context |
| `Logger` | `credo.Logger(ctx)` of `Start` | The logger of the listener's records |

## Lifecycle

The listener is an ingress component by its type, so `app.Manage(listener)` needs no option.

- **`Start`** opens the connection and issues `LISTEN` for each channel, in the order of their names, within ten seconds or the start's deadline. A failure fails the start unless `OptionalStart` is set. A listener without a channel fails it always. A listener starts once.
- **`Ready`** returns nil unless `UnreadyWhenDisconnected` is set.
- **`Shutdown`** cancels the context of the handler that runs, waits until it has returned or the deadline ends, and closes the connection. Notifications received and not yet handled are dropped.

## Delivery

- At most once. A notification sent while the listener is not connected is lost.
- The callbacks run each time listening has begun, the first time included, in the order of their registration and before any notification. One that arrives meanwhile is kept and handled after them.
- Handlers run one at a time, in the order of arrival, across all channels.
- The context of a handler or callback carries the listener's logger, and ends with the shutdown or after `HandlerTimeout`. Code that ignores it holds what is behind it.
- A handler or a callback that returns an error, panics or ends its goroutine is logged, and the listener goes on. Nothing is delivered again. A panic is a `*credo.PanicError` of phase `PanicHandler` or `PanicOnListening`.

## The Connection

The listener holds one connection outside any pool. After thirty seconds without a notification it sends the server a ping and gives the connection up when no answer comes within ten seconds, since a connection whose other end has vanished is otherwise indistinguishable from a quiet one.

A lost connection is opened again after a wait chosen uniformly between half a ceiling and the ceiling, never below three seconds. The ceiling starts at three seconds and doubles to one minute, as a continuous worker's does ([worker spec](worker.md)). It starts over after a connection that lasted a minute.

## Log Records

Every record carries `module=pglisten`.

| Message | Level | Attributes |
| --- | --- | --- |
| `pglisten: the first connection failed; starting without it, and trying again` | Error | `error` |
| `pglisten: the connection was lost; notifications are missed until it is back` | Error | `error` |
| `pglisten: listening again` | Info | |
| `pglisten: a notification's handler failed` | Error | `channel`, `error`, `stack` for a panic |
| `pglisten: a listening callback failed` | Error | `error`, `stack` for a panic |

The attempts that fail during an outage are not logged; the last one's error is what `Ready` reports. The payload is not logged.
