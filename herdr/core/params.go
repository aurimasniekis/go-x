package core

import (
	"encoding/json"
	"time"
)

// The structs below are the wire form of each method's params, field for
// field as the core's schema names them. The exported request types are
// converted to them, so durations become seconds and bytes base64; the
// schema conformance test checks them against testdata.

type emptyParams struct{}

type terminalParams struct {
	Terminal string `json:"terminal"`
	Caller   string `json:"caller,omitempty"`
}

type runParams struct {
	Argv          []string          `json:"argv,omitempty"`
	Line          string            `json:"line,omitempty"`
	Size          *Size             `json:"size,omitempty"`
	Display       *Display          `json:"display,omitempty"`
	Name          string            `json:"name,omitempty"`
	Cwd           string            `json:"cwd,omitempty"`
	On            string            `json:"on,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	Labels        map[string]string `json:"labels,omitempty"`
	Parent        string            `json:"parent,omitempty"`
	NoParent      bool              `json:"no_parent,omitempty"`
	NoNotify      bool              `json:"no_notify,omitempty"`
	OutliveParent bool              `json:"outlive_parent,omitempty"`
	Remove        bool              `json:"rm,omitempty"`
	Keep          bool              `json:"keep,omitempty"`
	Wait          bool              `json:"wait,omitempty"`
	Timeout       *float64          `json:"timeout,omitempty"`
	Caller        string            `json:"caller,omitempty"`
}

type listParams struct {
	All    bool              `json:"all,omitempty"`
	On     string            `json:"on,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
}

type keepParams struct {
	Terminal string `json:"terminal"`
	Keep     bool   `json:"keep"`
}

type labelParams struct {
	Terminal string            `json:"terminal"`
	Labels   map[string]string `json:"labels"`
}

type readParams struct {
	Terminal string `json:"terminal"`
	Caller   string `json:"caller,omitempty"`
	Lines    int    `json:"lines,omitempty"`
}

type attachParams struct {
	Terminal            string   `json:"terminal"`
	Observe             bool     `json:"observe,omitempty"`
	ResizeNotifications bool     `json:"resize_notifications,omitempty"`
	SizeControl         bool     `json:"size_control,omitempty"`
	History             int      `json:"history,omitempty"`
	Cols                int      `json:"cols"`
	Rows                int      `json:"rows"`
	Display             *Display `json:"display,omitempty"`
	Resumed             bool     `json:"resumed,omitempty"`
	Caller              string   `json:"caller,omitempty"`
}

type attachResult struct {
	Channel             uint32   `json:"channel"`
	Terminal            Terminal `json:"terminal"`
	ResizeNotifications bool     `json:"resize_notifications"`
	AutomaticInput      bool     `json:"automatic_input"`
	SizeControl         bool     `json:"size_control"`
}

type subscribeParams struct {
	Terminal   string            `json:"terminal,omitempty"`
	ChildrenOf string            `json:"children_of,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	Docs       []string          `json:"docs,omitempty"`
}

type subscribeResult struct {
	Seq       uint64     `json:"seq"`
	Terminals []Terminal `json:"terminals"`
	Channel   *uint32    `json:"channel,omitempty"`
}

type sendParams struct {
	Terminal string      `json:"terminal"`
	Text     string      `json:"text"`
	Force    bool        `json:"force,omitempty"`
	If       StatusState `json:"if,omitempty"`
	Wait     bool        `json:"wait,omitempty"`
	Timeout  *float64    `json:"timeout,omitempty"`
	Caller   string      `json:"caller,omitempty"`
}

type waitParams struct {
	Terminal string   `json:"terminal,omitempty"`
	Children Children `json:"children,omitempty"`
	Output   string   `json:"output,omitempty"`
	Timeout  *float64 `json:"timeout,omitempty"`
	Caller   string   `json:"caller,omitempty"`
}

type keysParams struct {
	Terminal string   `json:"terminal"`
	Caller   string   `json:"caller,omitempty"`
	Keys     []string `json:"keys"`
}

type interruptParams struct {
	Terminal string   `json:"terminal"`
	Timeout  *float64 `json:"timeout,omitempty"`
}

type putParams struct {
	Terminal string `json:"terminal"`
	Name     string `json:"name"`
	Data     string `json:"data"`
}

type putBeginParams struct {
	Terminal string `json:"terminal"`
	Name     string `json:"name"`
	Bytes    int    `json:"bytes"`
	Transfer string `json:"transfer"`
}

type putBeginResult struct {
	Transfer string `json:"transfer"`
}

type putPieceParams struct {
	Transfer string `json:"transfer"`
	Offset   int    `json:"offset"`
	Data     string `json:"data"`
}

type putPieceResult struct {
	Bytes int `json:"bytes"`
}

type putTransferParams struct {
	Transfer string `json:"transfer"`
}

type execParams struct {
	Argv    []string          `json:"argv,omitempty"`
	Line    string            `json:"line,omitempty"`
	On      string            `json:"on,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Timeout *float64          `json:"timeout,omitempty"`
	Input   *string           `json:"input,omitempty"`
}

type execResult struct {
	Code      *int   `json:"code,omitempty"`
	Signal    *int   `json:"signal,omitempty"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated"`
	TimedOut  bool   `json:"timed_out"`
	MS        int64  `json:"ms"`
}

type fileReadParams struct {
	Path   string `json:"path"`
	On     string `json:"on,omitempty"`
	Cwd    string `json:"cwd,omitempty"`
	Offset int    `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

type fileWriteParams struct {
	Path string `json:"path"`
	On   string `json:"on,omitempty"`
	Cwd  string `json:"cwd,omitempty"`
	Data string `json:"data"`
}

type fileEditParams struct {
	Path  string `json:"path"`
	On    string `json:"on,omitempty"`
	Cwd   string `json:"cwd,omitempty"`
	Edits []Edit `json:"edits"`
}

type docGetParams struct {
	Name string `json:"name"`
	On   string `json:"on,omitempty"`
}

type docSetParams struct {
	Name    string          `json:"name"`
	Value   json.RawMessage `json:"value"`
	Version uint64          `json:"version"`
	On      string          `json:"on,omitempty"`
}

type docSetResult struct {
	Version uint64 `json:"version"`
}

type machineAddParams struct {
	Target    string `json:"target,omitempty"`
	Via       string `json:"via,omitempty"`
	Name      string `json:"name,omitempty"`
	Session   string `json:"session,omitempty"`
	Temporary bool   `json:"temporary,omitempty"`
}

type machineParams struct {
	Machine string `json:"machine"`
}

type machineRenameParams struct {
	Machine string `json:"machine"`
	NewName string `json:"new_name"`
}

type machineRmParams struct {
	Machine string `json:"machine"`
	SSHOnly bool   `json:"ssh_only,omitempty"`
}

type machineListResult struct {
	Machines []MachineView `json:"machines"`
}

type removeResult struct {
	Removed string `json:"removed"`
}

type stopResult struct {
	Stopped bool `json:"stopped"`
}

type restartParams struct {
	Environment map[string]string `json:"environment,omitempty"`
}

type templatesResult struct {
	Templates []TemplateInfo `json:"templates"`
}

type helloParams struct {
	Framed     bool `json:"framed"`
	Generation int  `json:"generation,omitempty"`
}

// seconds converts a duration to the core's float seconds; zero or less
// leaves the field out, so the core's default applies.
func seconds(d time.Duration) *float64 {
	if d <= 0 {
		return nil
	}
	s := d.Seconds()
	return &s
}
