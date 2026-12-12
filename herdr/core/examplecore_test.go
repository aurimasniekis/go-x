package core_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/fakecore"
	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

// exampleCore connects a Client to a small scripted core, standing in
// for core.Dial in the examples. It knows one terminal, t1 named
// "build", one text file and one document, and answers every method the
// examples call; anything else would block, so add a case before using
// a new method in an example.
func exampleCore(ctx context.Context) *core.Client {
	term := core.Terminal{
		Address: "t1", Name: "build", Argv: []string{"sh", "-c", "make"}, Cwd: "/src",
		State: core.StateLive, Labels: map[string]string{"role": "build"}, Cols: 80, Rows: 24,
	}
	var (
		waits   int
		file    string
		doc     = json.RawMessage(`{"runs":1}`)
		docVer  = uint64(1)
		docSets int
	)
	handler := func(c *fakecore.Core, r fakecore.Request) bool {
		var p struct {
			Terminal string          `json:"terminal"`
			Name     string          `json:"name"`
			Data     string          `json:"data"`
			Path     string          `json:"path"`
			Edits    []core.Edit     `json:"edits"`
			Argv     []string        `json:"argv"`
			Value    json.RawMessage `json:"value"`
			Version  uint64          `json:"version"`
			Via      string          `json:"via"`
		}
		_ = json.Unmarshal(r.Params, &p)
		switch r.Method {
		case "terminal.run":
			done := term
			done.State, done.Reason, done.ExitCode = core.StateFinished, core.ReasonExited, new(0)
			_ = c.Reply(r, core.RunResult{Terminal: done, Output: "ok\n", Wait: &core.WaitResult{
				Terminal: "t1", Ended: true, Reason: core.WaitExit, ExitCode: new(0), Children: []core.WaitResult{},
			}})
		case "terminal.get":
			if p.Terminal != "t1" && p.Terminal != "build" {
				_ = c.ReplyError(r, fakecore.RPCError{
					Kind: "not_found", Message: "no terminal " + p.Terminal, Hint: "hc list shows the terminals",
				})
				break
			}
			_ = c.Reply(r, term)
		case "terminal.send":
			_ = c.Reply(r, core.SendResult{Status: core.StatusWorking, Turn: 3, Started: new(true)})
		case "terminal.wait":
			// The first wait checks in on its timeout; the next one ends.
			waits++
			if waits == 1 {
				_ = c.Reply(r, core.WaitResult{
					Terminal: "t1", Reason: core.WaitTimeout, Status: core.StatusWorking, Turn: 3, Children: []core.WaitResult{},
				})
				break
			}
			_ = c.Reply(r, core.WaitResult{
				Terminal: "t1", Ended: true, Reason: core.WaitStatus, Status: core.StatusDone, Turn: 4, Children: []core.WaitResult{},
			})
		case "terminal.read":
			_ = c.Reply(r, core.Screen{Text: "$ make\nok\n$ ", Complete: true, How: "screen"})
		case "terminal.keys":
			_ = c.Reply(r, core.KeysResult{Status: core.StatusIdle, Turn: 4})
		case "terminal.put":
			data, _ := base64.StdEncoding.DecodeString(p.Data)
			_ = c.Reply(r, core.PutResult{Path: "/tmp/hc-put/t1/" + p.Name, Bytes: len(data)})
		case "machine.exec":
			_ = c.Reply(r, map[string]any{
				"code": 0, "stdout": base64.StdEncoding.EncodeToString([]byte("Linux\n")), "stderr": "",
				"truncated": false, "timed_out": false, "ms": 12,
			})
		case "file.write":
			data, _ := base64.StdEncoding.DecodeString(p.Data)
			file = string(data)
			_ = c.Reply(r, core.FileResult{Path: p.Path, Bytes: len(file)})
		case "file.edit":
			for _, e := range p.Edits {
				file = strings.Replace(file, e.Old, e.New, 1)
			}
			_ = c.Reply(r, core.FileResult{Path: p.Path, Bytes: len(file)})
		case "file.read":
			n := strings.Count(file, "\n")
			_ = c.Reply(r, core.FileReadResult{Text: file, First: 1, Last: n, Lines: n})
		case "doc.get":
			_ = c.Reply(r, core.Doc{Value: doc, Version: docVer})
		case "doc.set":
			docSets++
			if docSets == 1 {
				// Another writer gets in first.
				doc, docVer = json.RawMessage(`{"runs":2}`), docVer+1
			}
			if p.Version != docVer {
				_ = c.ReplyError(r, fakecore.RPCError{Kind: "conflict", Message: "document changed"})
				break
			}
			doc, docVer = p.Value, docVer+1
			_ = c.Reply(r, map[string]any{"version": docVer})
		case "machine.add":
			_ = c.Reply(r, core.Machine{Name: p.Name, Target: p.Via, Via: true, Host: "sandbox", Version: "0.1.23"})
		case "events.subscribe":
			_ = c.Reply(r, map[string]any{"seq": 1, "channel": 7, "terminals": []any{}})
			_ = c.Event(7, "event", map[string]any{"seq": 2, "type": "created", "terminal": "t1", "data": term})
			_ = c.Event(7, "event", map[string]any{
				"seq": 3, "type": "finished", "terminal": "t1",
				"data": map[string]any{"reason": "exited", "exit_code": 0, "finished_ms": 1},
			})
		case "terminal.attach":
			_ = c.Reply(r, map[string]any{"channel": 8, "terminal": term})
			_ = c.Send(8, wire.Resize, wire.Size(80, 24))
			_ = c.Send(8, wire.Data, []byte("building...\n"))
			_ = c.Send(8, wire.Close, []byte(`{"reason":"exited","exit_code":0}`))
		default:
			return false
		}
		return true
	}
	conn, _ := fakecore.Pipe(fakecore.Hello{}, handler)
	c, err := core.NewClient(ctx, conn)
	if err != nil {
		panic(err) // the scripted core always accepts the hello
	}
	return c
}
