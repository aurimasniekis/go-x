---
title: Monotonic generation and deterministic tests
weight: 30
summary: "When to use a Generator instead of New, how it keeps IDs of one millisecond in order, its limits, and how to inject a clock and entropy for repeatable tests."
---

`ulid.New` and `ulid.NewID` are stateless: each call reads the clock and
80 fresh random bits. Two ULIDs from the same millisecond therefore sort
in random order. A [`Generator`](../generator.go) fixes that, and its
options make the values it produces repeatable in tests.

## When you need a Generator

Use a Generator when the order of IDs created close together matters:

- rows inserted in a loop and later listed by ID, expecting insertion
  order;
- an event or audit log whose ID is also its sort key;
- cursors for pagination (`WHERE id > $1 ORDER BY id`), where two
  records of the same millisecond must not swap places between pages.

`New` is fine when IDs only need to be unique and roughly time-ordered,
for example request IDs.

## Set one up

The zero Generator is ready to use: it reads `time.Now` and
`crypto/rand`, and it is safe for concurrent use. Create one per process
(or per component) and pass it to the code that creates IDs:

```go
type Store struct {
    db  *sql.DB
    ids *ulid.Generator
}

func NewStore(db *sql.DB, ids *ulid.Generator) *Store {
    if ids == nil {
        ids = new(ulid.Generator)
    }
    return &Store{db: db, ids: ids}
}

func (s *Store) CreateOrder(ctx context.Context, customer UserID) (OrderID, error) {
    id := ulid.NewIDWith[Order](s.ids)
    _, err := s.db.ExecContext(ctx,
        `INSERT INTO orders (id, customer) VALUES ($1, $2)`, id, customer)
    if err != nil {
        return OrderID{}, fmt.Errorf("create order: %w", err)
    }
    return id, nil
}
```

A Generator holds a mutex, so it must not be copied after first use:
keep a `*ulid.Generator`, as above. `go vet` reports copies.

`g.New()` returns a plain ULID, `ulid.NewIDWith[K](g)` a typed ID. Both
use the generator's clock.

## How ordering works

For each millisecond it has used recently, the generator remembers the
newest ULID it issued:

1. The first ULID of a millisecond gets fresh randomness with its top bit
   cleared. That leaves room for 2^71 further steps, so the random part
   cannot overflow in practice.
2. Every later ULID of that millisecond adds a random step between 1 and
   256 to the previous one. The result is strictly greater, but the next
   ULID cannot be guessed by adding one.

Order is guaranteed only **within one Generator**. Two generators, two
processes or two replicas each keep their own state; their ULIDs of the
same millisecond interleave in random order. If you need one total order
across machines, assign IDs in one place, such as the database writer.

### Interleaved times and NewAt

Because each millisecond is tracked on its own, order survives callers
that jump between times. `g.NewAt(t)` and `ulid.NewIDAt[K](g, t)` take the
time from the caller, which is how you import or backfill records with
their original timestamps:

```go
for _, rec := range records {
    rec.ID = ulid.NewIDAt[Order](gen, rec.CreatedAt)
}
```

Records with the same `CreatedAt` millisecond get IDs in loop order, even
if other times come in between. The generator remembers the 4096
most recently used distinct milliseconds; using a millisecond again
refreshes it, so one in constant use (a frozen test clock) is never
forgotten. When a millisecond falls out of that window and is used again, its next ULID gets fresh randomness and may sort before
the ones issued earlier for it. Only callers that spread work over more
than 4096 different milliseconds and then return to an old one notice
this.

### Panics

`Generator.New`, `Generator.NewAt`, `NewIDWith` and `NewIDAt` panic if the
time, from the clock or the argument, is before 1970 or after the year
10889 (`ulid.MaxTimestamp` milliseconds). Such a time is a programming error. Watch for it in two
places:

- a clock from `WithClock` that returns the zero `time.Time` (year 1),
  for example an uninitialised test clock;
- `NewAt` with a timestamp read from untrusted data. Check the range
  first if the data may be wrong.

## Deterministic tests

Two options make a Generator repeatable. Both are for tests: production
code uses the zero Generator or `NewGenerator()` without options.

| Option | Default | Called |
| ------ | ------- | ------ |
| `WithClock(func() time.Time)` | `time.Now` | by `New` and `NewIDWith`, outside the generator's lock |
| `WithEntropy(func([]byte))` | `crypto/rand` | for every ULID, inside the generator's lock |

`NewIDAt` and `NewAt` take the time from their argument and never call
the clock. Nil options are ignored.

### Readable values with zero entropy

An entropy function that fills with zeros makes each millisecond start at
an all-zero random part and every later ULID step by exactly one. The
values are easy to write down in a test:

```go
func TestCreateOrder(t *testing.T) {
    t.Parallel()

    gen := ulid.NewGenerator(
        ulid.WithClock(func() time.Time { return time.UnixMilli(1700000000000) }),
        ulid.WithEntropy(func(b []byte) { clear(b) }),
    )
    store := NewStore(openTestDB(t), gen)

    first, err := store.CreateOrder(t.Context(), customer)
    if err != nil {
        t.Fatal(err)
    }
    second, err := store.CreateOrder(t.Context(), customer)
    if err != nil {
        t.Fatal(err)
    }

    if got, want := first.String(), "ord_01hf7yat000000000000000000"; got != want {
        t.Errorf("first = %s, want %s", got, want)
    }
    if got, want := second.String(), "ord_01hf7yat000000000000000001"; got != want {
        t.Errorf("second = %s, want %s", got, want)
    }
}
```

Each generator has its own state, so parallel tests that each build their
own generator do not affect each other.

### Realistic values with a seeded source

To exercise code with values that look random but repeat on every run,
seed a source from `math/rand/v2`:

```go
src := rand.NewChaCha8([32]byte{}) // any fixed seed
gen := ulid.NewGenerator(
    ulid.WithClock(clock),
    ulid.WithEntropy(func(b []byte) { _, _ = src.Read(b) }),
)
```

The entropy function runs under the generator's lock, so a source that is
not safe for concurrent use is fine as long as only this generator uses
it. It must fill the whole slice and cannot report an error.

### A clock that moves

A clock that advances on each call spreads IDs over time, for example to
test pagination by time:

```go
now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
var mu sync.Mutex
clock := func() time.Time {
    mu.Lock()
    defer mu.Unlock()
    t := now
    now = now.Add(time.Millisecond)
    return t
}
gen := ulid.NewGenerator(ulid.WithClock(clock))
```

The generator calls the clock without holding its lock, so a clock used
from several goroutines needs its own synchronisation, as here. A clock
used by one goroutine can drop the mutex.

Never use these options in production: a predictable clock or entropy
source makes IDs guessable. The [examples](examples.md) show
`WithClock`, `WithEntropy` and `Generator.NewAt` running with their
output.
