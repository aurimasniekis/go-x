package config

import "strconv"

// Layer names a configuration layer. Later layers override earlier ones:
// defaults, then the YAML file, then the environment (the real environment
// over the .env file), then flags.
type Layer string

// The layers, in precedence order (lowest first).
const (
	// LayerDefault is a default tag, or the zero value when there is none.
	LayerDefault Layer = "default"
	// LayerFile is the YAML file.
	LayerFile Layer = "file"
	// LayerDotenv is a variable from the .env file ([Options.Dotenv]).
	LayerDotenv Layer = "dotenv"
	// LayerEnv is a variable from the process environment.
	LayerEnv Layer = "env"
	// LayerFlag is a command-line flag ([Options.Flags]).
	LayerFlag Layer = "flag"
)

// Source says where a value came from.
type Source struct {
	// Layer is the layer that set the value.
	Layer Layer
	// Name is the file path (LayerFile), the variable name (LayerEnv,
	// LayerDotenv; NAME_FILE when a secret came from a file) or the flag
	// ("--http.addr"). It is empty for LayerDefault.
	Name string
	// Line is the 1-based line in the YAML file (LayerFile) or the .env file
	// (LayerDotenv), or 0.
	Line int
}

// String returns the source as text: "default", "file config.yaml:12",
// "env APP_HTTP_ADDR", "dotenv APP_HTTP_ADDR (line 3)" or "flag --http.addr".
// The zero Source is "".
func (s Source) String() string {
	switch {
	case s.Layer == "":
		return ""
	case s.Name == "":
		return string(s.Layer)
	case s.Line == 0:
		return string(s.Layer) + " " + s.Name
	case s.Layer == LayerDotenv:
		return string(s.Layer) + " " + s.Name + " (line " + strconv.Itoa(s.Line) + ")"
	default:
		return string(s.Layer) + " " + s.Name + ":" + strconv.Itoa(s.Line)
	}
}
