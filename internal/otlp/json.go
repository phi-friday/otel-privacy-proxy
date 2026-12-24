package otlp

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
)

// errInvalid never describes the input, because payloads are private.
var errInvalid = errors.New("invalid OTLP JSON")

// ProtoJSON writes 64-bit integers as strings but also accepts JSON numbers.
// Keep the original digits instead of rounding timestamps and counts to float64.
var exactNumbers = json.WithUnmarshalers(json.UnmarshalFromFunc(
	func(dec *jsontext.Decoder, value *any) error {
		if dec.PeekKind() != '0' {
			return errors.ErrUnsupported
		}
		number, err := dec.ReadValue()
		if err != nil {
			return err
		}
		*value = number.Clone()
		return nil
	},
))

// Decode parses JSON into maps, slices and scalars. Numbers become [jsontext.Value].
func Decode(data []byte) (any, error) {
	var value any
	if err := json.Unmarshal(data, &value, exactNumbers); err != nil {
		return nil, errInvalid
	}
	return value, nil
}

// Field returns a member of a JSON object, or nil if value is not an object or has no such member.
func Field(value any, key string) any {
	object, _ := value.(map[string]any)
	return object[key]
}

func list(parent any, key string) ([]any, error) {
	items, ok := Field(parent, key).([]any)
	if !ok {
		return nil, errInvalid
	}
	return items, nil
}

func hasKey(attribute any, key string) bool {
	return Field(attribute, "key") == key
}
