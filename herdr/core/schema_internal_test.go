package core

import (
	"encoding/json"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The schema conformance test checks this package's wire types against
// herdr-core's OpenRPC documents in testdata: every method is mapped,
// every param and result property has a JSON-tagged field and the
// reverse, required fields are not pointers or omitempty, nullable fields
// are pointers, slices, maps or omitempty, and kinds match. It runs
// offline, so it is also the drift check when testdata is updated.

type schemaMapping struct {
	params reflect.Type
	result reflect.Type // nil: the raw OpenRPC document
	// experimental marks methods absent from the released schema.
	experimental bool
	// omit lists params this package deliberately never sends.
	omit []string
}

func typeOf[T any]() reflect.Type { return reflect.TypeFor[T]() }

var schemaMethods = map[string]schemaMapping{
	"hello":          {params: typeOf[helloParams](), result: typeOf[HelloResult](), omit: []string{"calls_you", "core", "features"}},
	"server.status":  {params: typeOf[emptyParams](), result: typeOf[ServerStatus]()},
	"server.stop":    {params: typeOf[emptyParams](), result: typeOf[stopResult]()},
	"server.restart": {params: typeOf[restartParams](), result: typeOf[stopResult]()},

	"terminal.run":       {params: typeOf[runParams](), result: typeOf[RunResult](), omit: []string{"die_with_parent"}},
	"templates.list":     {params: typeOf[emptyParams](), result: typeOf[templatesResult]()},
	"terminal.list":      {params: typeOf[listParams](), result: typeOf[ListResult]()},
	"terminal.get":       {params: typeOf[terminalParams](), result: typeOf[Terminal]()},
	"terminal.kill":      {params: typeOf[terminalParams](), result: typeOf[Terminal]()},
	"terminal.rm":        {params: typeOf[terminalParams](), result: typeOf[removeResult]()},
	"terminal.keep":      {params: typeOf[keepParams](), result: typeOf[Terminal]()},
	"terminal.label":     {params: typeOf[labelParams](), result: typeOf[Terminal]()},
	"terminal.read":      {params: typeOf[readParams](), result: typeOf[Screen]()},
	"terminal.attach":    {params: typeOf[attachParams](), result: typeOf[attachResult]()},
	"terminal.send":      {params: typeOf[sendParams](), result: typeOf[SendResult]()},
	"terminal.wait":      {params: typeOf[waitParams](), result: typeOf[WaitResult]()},
	"terminal.keys":      {params: typeOf[keysParams](), result: typeOf[KeysResult]()},
	"terminal.interrupt": {params: typeOf[interruptParams](), result: typeOf[InterruptResult]()},

	"terminal.put":        {params: typeOf[putParams](), result: typeOf[PutResult]()},
	"terminal.put_begin":  {params: typeOf[putBeginParams](), result: typeOf[putBeginResult]()},
	"terminal.put_chunk":  {params: typeOf[putPieceParams](), result: typeOf[putPieceResult]()},
	"terminal.put_finish": {params: typeOf[putTransferParams](), result: typeOf[PutResult]()},
	"terminal.put_abort":  {params: typeOf[putTransferParams](), result: typeOf[emptyParams]()},
	"machine.exec":        {params: typeOf[execParams](), result: typeOf[execResult]()},
	"file.read":           {params: typeOf[fileReadParams](), result: typeOf[FileReadResult]()},
	"file.write":          {params: typeOf[fileWriteParams](), result: typeOf[FileResult]()},
	"file.edit":           {params: typeOf[fileEditParams](), result: typeOf[FileResult]()},
	"doc.get":             {params: typeOf[docGetParams](), result: typeOf[Doc]()},
	"doc.set":             {params: typeOf[docSetParams](), result: typeOf[docSetResult]()},
	"events.subscribe":    {params: typeOf[subscribeParams](), result: typeOf[subscribeResult]()},

	"machine.add":     {params: typeOf[machineAddParams](), result: typeOf[Machine]()},
	"machine.list":    {params: typeOf[emptyParams](), result: typeOf[machineListResult]()},
	"machine.connect": {params: typeOf[machineParams](), result: typeOf[MachineView]()},
	"machine.rename":  {params: typeOf[machineRenameParams](), result: typeOf[Machine]()},
	"machine.rm":      {params: typeOf[machineRmParams](), result: typeOf[removeResult]()},
	"rpc.discover":    {params: typeOf[emptyParams]()},

	"network.status":        {params: typeOf[emptyParams](), result: typeOf[NetworkStatus](), experimental: true},
	"network.leave":         {params: typeOf[emptyParams](), result: typeOf[NetworkLeaveResult](), experimental: true},
	"network.login.start":   {params: typeOf[networkLoginStartParams](), result: typeOf[NetworkLoginStart](), experimental: true},
	"network.login.wait":    {params: typeOf[emptyParams](), result: typeOf[NetworkLogin](), experimental: true},
	"network.login.cancel":  {params: typeOf[emptyParams](), result: typeOf[networkLoginCancelResult](), experimental: true},
	"network.invite.create": {params: typeOf[NetworkInviteRequest](), result: typeOf[NetworkInvite](), experimental: true},
	"network.invite.list":   {params: typeOf[emptyParams](), result: typeOf[networkInviteListResult](), experimental: true},
	"network.invite.cancel": {params: typeOf[networkInviteCancelParams](), result: typeOf[NetworkInviteCancelResult](), experimental: true},
	"network.relays":        {params: typeOf[networkRelaysParams](), result: typeOf[NetworkRelaysResult](), experimental: true},
	"machine.access":        {params: typeOf[MachineAccessRequest](), result: typeOf[NetworkAccessResult](), experimental: true},
	"machine.block":         {params: typeOf[machineBlockParams](), result: typeOf[NetworkBlockResult](), experimental: true},
}

type openRPC struct {
	Info struct {
		Version string `json:"version"`
	} `json:"info"`
	Methods []struct {
		Name   string `json:"name"`
		Params []struct {
			Name     string          `json:"name"`
			Required bool            `json:"required"`
			Schema   json.RawMessage `json:"schema"`
		} `json:"params"`
		Result struct {
			Schema json.RawMessage `json:"schema"`
		} `json:"result"`
		Errors []struct {
			Data struct {
				Kind string `json:"kind"`
			} `json:"data"`
		} `json:"errors"`
	} `json:"methods"`
	Components struct {
		Schemas map[string]json.RawMessage `json:"schemas"`
	} `json:"components"`
}

type jsonSchema struct {
	Ref                  string                     `json:"$ref"`
	Type                 any                        `json:"type"`
	AnyOf                []jsonSchema               `json:"anyOf"`
	Enum                 []any                      `json:"enum"`
	Properties           map[string]json.RawMessage `json:"properties"`
	Required             []string                   `json:"required"`
	Items                json.RawMessage            `json:"items"`
	AdditionalProperties json.RawMessage            `json:"additionalProperties"`
}

func loadSchema(t *testing.T, name string) *openRPC {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var doc openRPC
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	return &doc
}

func TestSchemaConformance(t *testing.T) {
	t.Parallel()
	released := loadSchema(t, "released.openrpc.json")
	full := loadSchema(t, "hc.openrpc.json")
	if released.Info.Version != SchemaVersion || full.Info.Version != SchemaVersion {
		t.Fatalf("testdata is %s/%s, SchemaVersion %s", released.Info.Version, full.Info.Version, SchemaVersion)
	}
	inReleased := map[string]bool{}
	for _, m := range released.Methods {
		inReleased[m.Name] = true
	}
	for _, doc := range []*openRPC{released, full} {
		// Fields only the unreleased schema has are checked against it;
		// the released one must merely be covered.
		c := &conformance{t: t, doc: doc, seen: map[string]bool{}, strict: doc == full}
		names := map[string]bool{}
		for i := range doc.Methods {
			m := &doc.Methods[i]
			names[m.Name] = true
			mp, ok := schemaMethods[m.Name]
			if !ok {
				t.Errorf("method %s (%s) has no mapping", m.Name, doc.Info.Version)
				continue
			}
			if mp.experimental == inReleased[m.Name] {
				t.Errorf("method %s: experimental=%v but released=%v", m.Name, mp.experimental, inReleased[m.Name])
			}
			params := fieldsOf(mp.params)
			for _, p := range m.Params {
				if slices.Contains(mp.omit, p.Name) {
					continue
				}
				f, ok := params[p.Name]
				if !ok {
					t.Errorf("%s: param %q has no field", m.Name, p.Name)
					continue
				}
				c.checkField(m.Name+"."+p.Name, f, p.Schema, p.Required)
			}
			if c.strict {
				names := map[string]bool{}
				for _, p := range m.Params {
					names[p.Name] = true
				}
				for name := range params {
					if !names[name] {
						t.Errorf("%s: field %q is not a param", m.Name, name)
					}
				}
			}
			if mp.result != nil {
				c.checkType(m.Name+" result", mp.result, m.Result.Schema)
			}
			for _, e := range m.Errors {
				if !knownKind(ErrorKind(e.Data.Kind)) {
					t.Errorf("%s: error kind %q has no constant", m.Name, e.Data.Kind)
				}
			}
		}
		if doc == full {
			for name := range schemaMethods {
				if !names[name] {
					t.Errorf("mapped method %s is not in the schema", name)
				}
			}
		}
	}
}

func knownKind(k ErrorKind) bool {
	switch k {
	case KindAlreadyAdded, KindBlocked, KindCancelled, KindConfig, KindConflict, KindDenied,
		KindEditFailed, KindFinished, KindHCMissing, KindIncompatible, KindInternal,
		KindInvalidParams, KindInvalidTemplate, KindIO, KindLive, KindMachineUnknown,
		KindNameTaken, KindNeedsFramed, KindNeedsTarget, KindNeedsUpdate, KindNotFound,
		KindNotText, KindSpawnFailed, KindStatusMismatch, KindUnavailable, KindUnreachable,
		KindUnsupportedGeneration, KindParseError, KindInvalidRequest, KindUnknownMethod, KindUsage:
		return true
	default:
		return false
	}
}

type field struct {
	typ       reflect.Type
	omitempty bool
}

// fieldsOf returns a struct's JSON fields by name, flattening embedded
// structs as encoding/json does.
func fieldsOf(t reflect.Type) map[string]field {
	out := map[string]field{}
	for f := range t.Fields() {
		tag, ok := f.Tag.Lookup("json")
		if f.Anonymous && !ok {
			maps.Copy(out, fieldsOf(f.Type))
			continue
		}
		if !ok || tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		out[name] = field{typ: f.Type, omitempty: strings.Contains(opts, "omitempty")}
	}
	return out
}

type conformance struct {
	t    *testing.T
	doc  *openRPC
	seen map[string]bool
	// strict also reports Go fields the schema lacks.
	strict bool
}

func (c *conformance) resolve(raw json.RawMessage) (jsonSchema, bool) {
	var s jsonSchema
	if err := json.Unmarshal(raw, &s); err != nil {
		// A bare `true` schema accepts any value.
		return jsonSchema{}, false
	}
	nullable := false
	if len(s.AnyOf) > 0 {
		var rest []jsonSchema
		for i := range s.AnyOf {
			if s.AnyOf[i].Type == "null" {
				nullable = true
				continue
			}
			rest = append(rest, s.AnyOf[i])
		}
		if len(rest) == 1 {
			s = rest[0]
		}
	}
	if list, ok := s.Type.([]any); ok {
		var keep []any
		for _, v := range list {
			if v == "null" {
				nullable = true
				continue
			}
			keep = append(keep, v)
		}
		if len(keep) == 1 {
			s.Type = keep[0]
		} else {
			s.Type = keep
		}
	}
	return s, nullable
}

func (c *conformance) component(ref string) json.RawMessage {
	name := strings.TrimPrefix(ref, "#/components/schemas/")
	raw, ok := c.doc.Components.Schemas[name]
	if !ok {
		c.t.Errorf("unknown $ref %s", ref)
	}
	return raw
}

func (c *conformance) checkField(path string, f field, raw json.RawMessage, required bool) {
	_, nullable := c.resolve(raw)
	isRaw := f.typ == reflect.TypeFor[json.RawMessage]()
	if required && !isRaw && (f.typ.Kind() == reflect.Pointer || f.omitempty) {
		c.t.Errorf("%s: required but pointer or omitempty", path)
	}
	if nullable && !f.omitempty && !isRaw {
		switch f.typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		default:
			c.t.Errorf("%s: nullable but %s without omitempty", path, f.typ)
		}
	}
	c.checkType(path, f.typ, raw)
}

func (c *conformance) checkType(path string, t reflect.Type, raw json.RawMessage) {
	if t == reflect.TypeFor[json.RawMessage]() {
		return
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	s, _ := c.resolve(raw)
	if s.Ref != "" {
		raw = c.component(s.Ref)
		key := s.Ref + "=" + t.String()
		if c.seen[key] {
			return
		}
		c.seen[key] = true
		s, _ = c.resolve(raw)
	}
	switch {
	case len(s.Enum) > 0:
		if t.Kind() != reflect.String {
			c.t.Errorf("%s: enum but %s", path, t)
		}
		return
	case len(s.Properties) > 0 || (s.Type == "object" && t.Kind() == reflect.Struct):
		if t.Kind() != reflect.Struct {
			c.t.Errorf("%s: object but %s", path, t)
			return
		}
		c.checkObject(path, t, s)
		return
	}
	switch s.Type {
	case "string":
		if t.Kind() != reflect.String {
			c.t.Errorf("%s: string but %s", path, t)
		}
	case "boolean":
		if t.Kind() != reflect.Bool {
			c.t.Errorf("%s: boolean but %s", path, t)
		}
	case "integer":
		switch t.Kind() {
		case reflect.Int, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint32, reflect.Uint64:
		default:
			c.t.Errorf("%s: integer but %s", path, t)
		}
	case "number":
		if t.Kind() != reflect.Float64 {
			c.t.Errorf("%s: number but %s", path, t)
		}
	case "array":
		if t.Kind() != reflect.Slice {
			c.t.Errorf("%s: array but %s", path, t)
			return
		}
		if len(s.Items) > 0 {
			c.checkType(path+"[]", t.Elem(), s.Items)
		}
	case "object":
		if t.Kind() != reflect.Map {
			c.t.Errorf("%s: map but %s", path, t)
			return
		}
		if len(s.AdditionalProperties) > 0 && string(s.AdditionalProperties) != "true" {
			c.checkType(path+"{}", t.Elem(), s.AdditionalProperties)
		}
	}
}

func (c *conformance) checkObject(path string, t reflect.Type, s jsonSchema) {
	fields := fieldsOf(t)
	for name, raw := range s.Properties {
		f, ok := fields[name]
		if !ok {
			c.t.Errorf("%s: property %q has no field in %s", path, name, t)
			continue
		}
		c.checkField(path+"."+name, f, raw, slices.Contains(s.Required, name))
	}
	for name := range fields {
		if _, ok := s.Properties[name]; !ok && c.strict {
			c.t.Errorf("%s: field %q of %s is not in the schema", path, name, t)
		}
	}
}
