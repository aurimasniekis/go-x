package webapi_test

import (
	"encoding/json"
	"fmt"
)

func sprint(f string, a ...any) string { return fmt.Sprintf(f, a...) }

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
