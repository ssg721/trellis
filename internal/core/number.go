package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
)

// maxExponent bounds how far a number's decimal point may move. Without a
// bound, a request like 1e1000000000 would expand to a billion digits.
const maxExponent = 1000

// NormalizeNumber writes a JSON number in its shortest exact decimal form:
// no exponent, no trailing zeros after the point, no "-0".
// "30.0", "30.00" and "3e1" all give "30"; "1.50" gives "1.5"; "-0.0" gives "0".
// The number is read as text, never through float64, so no digit is lost.
// Postgres prints numeric values the same way, without an exponent.
func NormalizeNumber(s string) (string, error) {
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	mant, expPart, hasExp := strings.Cut(strings.ToLower(s), "e")
	intPart, frac, hasPoint := strings.Cut(mant, ".")
	if intPart == "" || !allDigits(intPart) || !allDigits(frac) || (hasPoint && frac == "") || (hasExp && expPart == "") {
		return "", fmt.Errorf("invalid number %q", s)
	}
	exp := 0
	if hasExp {
		e, err := strconv.Atoi(expPart)
		if err != nil || e > maxExponent || e < -maxExponent {
			return "", fmt.Errorf("number exponent out of range: %q", s)
		}
		exp = e
	}

	// value = digits × 10^exp
	digits := strings.TrimLeft(intPart+frac, "0")
	exp -= len(frac)
	trimmed := strings.TrimRight(digits, "0")
	exp += len(digits) - len(trimmed)
	digits = trimmed
	if digits == "" {
		return "0", nil
	}
	if exp+len(digits) > maxExponent || exp < -maxExponent {
		return "", fmt.Errorf("number out of range: %q", s)
	}

	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	switch {
	case exp >= 0:
		b.WriteString(digits)
		b.WriteString(strings.Repeat("0", exp))
	case -exp >= len(digits):
		b.WriteString("0.")
		b.WriteString(strings.Repeat("0", -exp-len(digits)))
		b.WriteString(digits)
	default:
		point := len(digits) + exp
		b.WriteString(digits[:point])
		b.WriteByte('.')
		b.WriteString(digits[point:])
	}
	return b.String(), nil
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// DecodeJSON reads one JSON value, keeping numbers as json.Number so no digit
// is lost. Trailing data after the value is an error.
func DecodeJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the JSON value")
	}
	return v, nil
}

// NormalizeValue returns a copy of v with every json.Number normalised,
// inside objects and arrays too. Strings are never touched.
func NormalizeValue(v any) (any, error) {
	switch x := v.(type) {
	case json.Number:
		n, err := NormalizeNumber(string(x))
		return json.Number(n), err
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			n, err := NormalizeValue(e)
			if err != nil {
				return nil, err
			}
			out[k] = n
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			n, err := NormalizeValue(e)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	case float64: // values not decoded with UseNumber, such as YAML defaults
		return NormalizeValue(json.Number(strconv.FormatFloat(x, 'g', -1, 64)))
	case int:
		return json.Number(strconv.Itoa(x)), nil
	case int64:
		return json.Number(strconv.FormatInt(x, 10)), nil
	case uint64:
		return json.Number(strconv.FormatUint(x, 10)), nil
	default:
		return v, nil
	}
}

// EncodeJSON writes v compactly with sorted keys and without HTML escaping.
func EncodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// SameJSON compares two values as JSON, numbers in their normalised form.
func SameJSON(a, b any) bool {
	if reflect.DeepEqual(a, b) {
		return true // the usual case, without encoding either
	}
	na, err1 := NormalizeValue(a)
	nb, err2 := NormalizeValue(b)
	if err1 != nil || err2 != nil {
		return false
	}
	ja, err1 := EncodeJSON(na)
	jb, err2 := EncodeJSON(nb)
	return err1 == nil && err2 == nil && string(ja) == string(jb)
}
