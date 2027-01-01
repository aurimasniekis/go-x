package live

import "errors"

// The errors a [Value] returns or reports. Match them with [errors.Is].
var (
	// ErrUnchanged is returned by a [Loader] whose source is still at the
	// sequence it was given. It confirms the current snapshot.
	ErrUnchanged = errors.New("live: unchanged")

	// ErrNotLoaded is returned by [Value.Get] and [Value.GetFresh] before
	// the first successful load.
	ErrNotLoaded = errors.New("live: not loaded")

	// ErrStale is returned by [Value.Get] and [Value.GetFresh] when the
	// snapshot has not been confirmed recently enough.
	ErrStale = errors.New("live: stale")

	// ErrSequenceRegressed reports a load that returned a lower sequence
	// than the current one, as a source restored from a backup does. The
	// current snapshot is kept but not confirmed.
	ErrSequenceRegressed = errors.New("live: sequence regressed")

	// ErrRevisionConflict reports a load that returned the current sequence
	// with another revision. The current snapshot is kept but not confirmed.
	ErrRevisionConflict = errors.New("live: revision differs at the same sequence")

	// ErrInvalidSnapshot reports a loader that broke its contract: a
	// snapshot with sequence 0, or [ErrUnchanged] before any snapshot.
	ErrInvalidSnapshot = errors.New("live: invalid snapshot")

	// ErrLoadTimeout reports a load that did not finish within the load
	// timeout.
	ErrLoadTimeout = errors.New("live: load timed out")

	// ErrLoaderPanic reports a loader that panicked or otherwise did not
	// return. The panic is recovered.
	ErrLoaderPanic = errors.New("live: loader panicked")

	// ErrInvalidOption is returned by [New] for a bad option or a nil
	// loader, by [Value.GetFresh] for a negative age and by [Value.Run] on a
	// zero Value.
	ErrInvalidOption = errors.New("live: invalid option")
)
