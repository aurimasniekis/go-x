// Package speechtest helps test code that uses package speech without a
// network, a model or a clock.
//
// [Recognizer] is a scripted [speech.Recognizer]: each session lists the
// events it emits and the failure it ends with, triggered by the audio the
// code under test writes, so retry, fallback and replay logic can be driven
// deterministically. [Synthesizer] is a fake [speech.Synthesizer] and
// [speech.StreamSynthesizer] whose audio is a fixed tone with character
// alignment, one fixed duration per character.
//
// [Run] and [RunSynthesizer] are conformance suites for provider
// implementations: they check the stream contract (idempotent Close,
// [speech.ErrClosed] after Close, iteration that ends on Close and on
// context cancellation) against a provider wired to a fake server.
//
//	func TestConformance(t *testing.T) {
//		speechtest.Run(t, func(t *testing.T) speech.Recognizer {
//			return newProviderAgainstFakeServer(t)
//		})
//	}
//
// All types are safe for concurrent use and need no network.
package speechtest
