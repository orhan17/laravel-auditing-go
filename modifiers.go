package auditing

import (
	"encoding/base64"
	"fmt"
	"strings"
)

// Modifier changes an attribute's value before an audit stores it, such as
// hiding most of a card number. A model returns its modifiers from an
// AuditModifiers method:
//
//	func (*Customer) AuditModifiers() map[string]auditing.Modifier {
//		return map[string]auditing.Modifier{
//			"card_number": auditing.LeftRedactor{},
//			"notes":       auditing.Base64Encoder{},
//		}
//	}
type Modifier interface {
	Modify(value any) any
}

// Decoder is a [Modifier] whose values can be read back, which
// [Transition] uses. A modifier without Decode, like a redactor, loses the
// value, so a model that has one can't transition.
type Decoder interface {
	Modifier
	Decode(value any) (any, error)
}

// LeftRedactor replaces all but the last tenth of a value with #, so
// "4111111111111111" becomes "##############11".
type LeftRedactor struct{}

// Modify redacts value.
func (LeftRedactor) Modify(value any) any {
	text, keep := redact(value)

	return strings.Repeat("#", len(text)-keep) + string(text[len(text)-keep:])
}

// RightRedactor replaces all but the first tenth of a value with #, so
// "4111111111111111" becomes "41##############".
type RightRedactor struct{}

// Modify redacts value.
func (RightRedactor) Modify(value any) any {
	text, keep := redact(value)

	return string(text[:keep]) + strings.Repeat("#", len(text)-keep)
}

// redact returns value's characters and how many of them a redactor keeps:
// a tenth, rounded up, and none of a single character.
func redact(value any) ([]rune, int) {
	text := []rune(fmt.Sprint(value))
	if value == nil {
		text = nil
	}
	total := len(text)
	tenth := (total + 9) / 10
	if total <= tenth {
		return text, total - min(total, 1)
	}

	return text, tenth
}

// Base64Encoder stores a value encoded as base64.
type Base64Encoder struct{}

// Modify encodes value.
func (Base64Encoder) Modify(value any) any {
	if value == nil {
		return nil
	}

	return base64.StdEncoding.EncodeToString([]byte(fmt.Sprint(value)))
}

// Decode decodes a value that Modify encoded.
func (Base64Encoder) Decode(value any) (any, error) {
	text, ok := value.(string)
	if !ok {
		return value, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return nil, fmt.Errorf("auditing: %w", err)
	}

	return string(decoded), nil
}
