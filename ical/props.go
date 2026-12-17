package ical

import (
	"strings"

	"github.com/emersion/go-ical"
)

// SetText sets the property name to the escaped text, like go-ical's
// Props.SetText, but without the VALUE=TEXT parameter go-ical adds to
// properties whose default type is not text: SEQUENCE and the TZOFFSET
// properties. Some CalDAV servers (Radicale, for one) reject such a
// parameter. For every other property the result is the same as
// Props.SetText.
func SetText(props ical.Props, name, text string) {
	p := ical.NewProp(name)
	p.SetText(text)
	if strings.HasPrefix(p.Name, "TZOFFSET") || p.Name == ical.PropSequence {
		p.Params.Del(ical.ParamValue)
	}
	props.Set(p)
}
