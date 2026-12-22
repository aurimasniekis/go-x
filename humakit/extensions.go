package humakit

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
)

// ErrExtensionName is returned, wrapped, by [ProblemError.SetExtension] and
// [DocumentExtensions] for an extension member name that is empty, already
// taken or one of the members a [ProblemError] writes itself: type, title,
// status, detail, instance, code, errors and $schema, in any letter case.
// Test for it with [errors.Is].
var ErrExtensionName = errors.New("humakit: invalid extension member name")

// Extensions holds the extension members of a [ProblemError] (RFC 9457
// §3.2). Its values are encoded JSON that only [ProblemError.SetExtension]
// and decoding can create; read one with [ProblemError.Extension] and remove
// one with delete.
type Extensions map[string]extension

// extension is one encoded member. It is a struct with an unexported field so
// that other packages cannot put a value under a reserved name.
type extension struct{ raw json.RawMessage }

// MarshalJSON returns the encoded value.
func (e extension) MarshalJSON() ([]byte, error) { return e.raw, nil }

// UnmarshalJSON keeps a copy of the encoded value.
func (e *extension) UnmarshalJSON(data []byte) error {
	e.raw = slices.Clone(data)
	return nil
}

// Schema keeps huma from registering a component schema for the type.
func (extension) Schema(huma.Registry) *huma.Schema { return &huma.Schema{} }

// extensionsField is the property huma derives from ProblemError.Extensions.
const extensionsField = "Extensions"

func reservedMember(name string) bool {
	return name == "" || slices.ContainsFunc(
		[]string{"type", "title", "status", "detail", "instance", "code", "errors", "$schema"},
		func(r string) bool { return strings.EqualFold(r, name) },
	)
}

// SetExtension adds the extension member name to the problem, replacing an
// earlier value of that name. It is written as a top-level member of the
// problem+json body, next to type, title and the other members.
//
// value is encoded as JSON right away, so later changes to it are not seen.
// SetExtension returns [ErrExtensionName], wrapped, for a reserved or empty
// name, and the encoding error, wrapped, for a value that cannot be encoded;
// the problem is then unchanged. It must not be called once the problem is
// shared between goroutines.
//
// Extension members are written in JSON only, not in other formats such as
// CBOR. Declare them for the OpenAPI document with [DocumentExtensions].
func (p *ProblemError) SetExtension(name string, value any) error {
	if reservedMember(name) {
		return fmt.Errorf("%w: %q", ErrExtensionName, name)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("humakit: encode extension member %q: %w", name, err)
	}
	if p.Extensions == nil {
		p.Extensions = Extensions{}
	}
	p.Extensions[name] = extension{raw: raw}
	return nil
}

// Extension returns the encoded value of the extension member name and
// whether the problem has it. It works for members added with
// [ProblemError.SetExtension] and for unknown members of a decoded problem.
// The result is a copy.
func (p *ProblemError) Extension(name string) (json.RawMessage, bool) {
	e, ok := p.Extensions[name]
	return slices.Clone(e.raw), ok
}

// DocumentExtensions adds the extension members described by T to the
// [ProblemError] schema of api's OpenAPI document. T is a struct whose fields
// describe one member each, with the usual huma tags (json, doc, format,
// example, ...); every member is optional in the schema, and T's own
// required tags are ignored. It only documents: [ProblemError.SetExtension]
// is what adds a member to a response, and it does not check values against
// T. Without this call the document is unchanged.
//
// Call it at start-up, after [Install] and before serving; operations may be
// registered before or after it. Several calls add their members together.
// It returns [ErrInvalidOption], wrapped, when T has no members, and
// [ErrExtensionName], wrapped, when a member name is reserved or already
// declared; the document is then unchanged.
func DocumentExtensions[T any](api huma.API) error {
	reg := api.OpenAPI().Components.Schemas
	src := huma.SchemaFromType(reg, reflect.TypeFor[T]())
	if src == nil || len(src.Properties) == 0 {
		return fmt.Errorf("%w: %v describes no extension members", ErrInvalidOption, reflect.TypeFor[T]())
	}
	ref := reg.Schema(reflect.TypeFor[ProblemError](), true, "ProblemError")
	dst := reg.SchemaFromRef(ref.Ref)
	for name := range src.Properties {
		// The Extensions property is the hidden one of the Go field.
		if _, taken := dst.Properties[name]; reservedMember(name) || (taken && name != extensionsField) {
			return fmt.Errorf("%w: %q", ErrExtensionName, name)
		}
	}
	maps.Copy(dst.Properties, src.Properties)
	dst.PrecomputeMessages()
	return nil
}
