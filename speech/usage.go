package speech

// Service names used in [Usage.Service].
const (
	// ServiceSTT is speech recognition, measured in seconds of audio sent.
	ServiceSTT = "stt"
	// ServiceTTS is speech synthesis, measured in characters of text sent.
	ServiceTTS = "tts"
)

// Usage is a billable amount of provider use, reported through a callback
// option such as [WithUsage] so applications can meter cost.
type Usage struct {
	// Service is [ServiceSTT] or [ServiceTTS].
	Service string
	// Provider is the provider's name.
	Provider string
	// Model is the model id when known, otherwise empty.
	Model string
	// Unit is what Amount counts: "seconds" or "characters".
	Unit string
	// Amount is the amount used since the previous report.
	Amount float64
}
