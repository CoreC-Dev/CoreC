package main

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

var integerBits = map[string]int{
	"int8": 8, "int16": 16, "int32": 32, "int64": 64,
	"uint8": 8, "uint16": 16, "uint32": 32, "uint64": 64,
}

func knownType(kind string) bool {
	switch kind {
	case "bool", "bytes", "string", "float32", "float64":
		return true
	}
	return integerBits[kind] != 0
}

func validScalar(kind string, value any) bool {
	switch kind {
	case "bool":
		_, ok := value.(bool)
		return ok
	case "string":
		_, ok := value.(string)
		return ok
	case "bytes":
		text, ok := value.(string)
		if !ok || strings.ContainsAny(text, "\r\n") {
			return false
		}
		_, err := base64.StdEncoding.Strict().DecodeString(text)
		return err == nil
	}
	n, ok := value.(json.Number)
	if !ok {
		return false
	}
	if bits := integerBits[kind]; bits != 0 {
		if kind[0] == 'u' {
			_, err := strconv.ParseUint(n.String(), 10, bits)
			return err == nil
		}
		_, err := strconv.ParseInt(n.String(), 10, bits)
		return err == nil
	}
	_, ok = finiteFloat(n, kind)
	return ok
}

func finiteFloat(n json.Number, kind string) (float64, bool) {
	bits := 64
	if kind == "float32" {
		bits = 32
	} else if kind != "float64" {
		return 0, false
	}
	f, err := strconv.ParseFloat(n.String(), bits)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	mantissa, _, _ := strings.Cut(strings.ToLower(n.String()), "e")
	return f, f != 0 || !strings.ContainsAny(mantissa, "123456789")
}

// Check the inverse in the same float width as the engine. Never replace the
// reviewed value or raw flag with this calculation on the wire.
func (t catalogTag) accepts(kind string, value any, raw bool) bool {
	scaled := !raw && (t.Scale != 0 || t.Offset != 0)
	integer := integerBits[t.Type] > 0
	if kind != t.Type && !(scaled && integer && kind == "float64" && (t.Scale != 1 || t.Offset != 0)) {
		return false
	}
	n, numeric := value.(json.Number)
	if !scaled || !numeric {
		return true
	}
	return t.inverseFits(kind, n, integer)
}

func (t catalogTag) inverseFits(kind string, n json.Number, integer bool) bool {
	width := "float64"
	if kind == "float32" {
		width = kind
	}
	input, ok := finiteFloat(n, width)
	if !ok || (integer && math.Abs(input) >= 1<<53) {
		return false
	}
	scale := t.Scale
	if scale == 0 {
		scale = 1
	}
	device := (input - t.Offset) / scale
	if math.IsInf(device, 0) || (device == 0 && input != t.Offset) {
		return false
	}
	if integer {
		if math.Abs(device) >= 1<<53 || math.Trunc(device) != device {
			return false
		}
		return validScalar(t.Type, json.Number(strconv.FormatInt(int64(device), 10)))
	}
	return validScalar(t.Type, json.Number(strconv.FormatFloat(device, 'g', -1, 64)))
}
