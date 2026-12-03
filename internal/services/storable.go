package services

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"monitor-central/internal/models"
)

// The error_logs table keeps the text of an error as text and its metadata as
// jsonb, and PostgreSQL refuses values that Go and protobuf accept. Left to the
// insert, such a record fails the whole batch as an internal error, which the
// agent retries forever, so it would block every error behind it. Ingestion
// rejects it as a record instead, which the agent quarantines.

// Limits of PostgreSQL's numeric type, which holds the numbers of a jsonb
// value: digits before and after the decimal point, written without exponent.
const (
	maxNumericIntegerDigits  = 131072
	maxNumericFractionDigits = 16383
)

// What codeAt finds in a JSON string besides a \u escape.
const (
	plainByte    = -1
	closingQuote = -2
)

// storableErrorText checks what PostgreSQL must store of an error's text.
func storableErrorText(app, env string, input models.ErrorLogInput) error {
	if len(input.Metadata) > 0 && (!json.Valid(input.Metadata) || !storableJSON(input.Metadata)) {
		return models.ErrInvalidMetadata
	}
	stack := ""
	if input.StackTrace != nil {
		stack = *input.StackTrace
	}
	if hasNUL(app, env, input.Message, stack) {
		return models.ErrInvalidText
	}
	return nil
}

// eventTime checks when a record says it happened: never in the future, and
// within what timestamptz accepts as the repositories write it (RFC 3339),
// which refuses years before 1.
func eventTime(t, now time.Time) error {
	switch {
	case t.After(now):
		return models.ErrFutureTimestamp
	case t.Year() < 1:
		return models.ErrInvalidTimestamp
	}
	return nil
}

// hasNUL reports whether a value holds the NUL character, which text refuses.
func hasNUL(values ...string) bool {
	for _, value := range values {
		if strings.IndexByte(value, 0) >= 0 {
			return true
		}
	}
	return false
}

// storableJSON reports whether jsonb accepts raw, which must be valid JSON:
// no \u0000 escape, no unpaired UTF-16 surrogate escape, and every number
// within numeric.
func storableJSON(raw []byte) bool {
	for i := 0; i < len(raw); i++ {
		ok := true
		switch c := raw[i]; {
		case c == '"':
			i, ok = jsonString(raw, i+1)
		case c == '-' || isDigit(c):
			i, ok = jsonNumber(raw, i)
			i-- // the loop moves past the number's last byte
		}
		if !ok {
			return false
		}
	}
	return true
}

// jsonString checks the string whose content starts at i and returns the
// index of its closing quote.
func jsonString(raw []byte, i int) (int, bool) {
	highSurrogate := false
	for ; i < len(raw); i++ {
		code, last, ok := codeAt(raw, i)
		lowSurrogate := code >= 0xDC00 && code <= 0xDFFF
		if !ok || code == 0 || highSurrogate != lowSurrogate {
			return last, false
		}
		if code == closingQuote {
			return last, true
		}
		highSurrogate = code >= 0xD800 && code <= 0xDBFF
		i = last
	}
	return i, true
}

// codeAt reads the string content at i: the code of a \u escape, closingQuote
// for the string's end, or plainByte. It returns the index of the last byte
// read.
func codeAt(raw []byte, i int) (code, last int, ok bool) {
	switch {
	case raw[i] == '"':
		return closingQuote, i, true
	case raw[i] != '\\':
		return plainByte, i, true
	case i+1 < len(raw) && raw[i+1] != 'u':
		return plainByte, i + 1, true
	case i+6 > len(raw):
		return 0, len(raw) - 1, false
	}
	value, err := strconv.ParseUint(string(raw[i+2:i+6]), 16, 16)
	return int(value), i + 5, err == nil
}

// jsonNumber checks the number that starts at i and returns the index of the
// byte after it.
func jsonNumber(raw []byte, i int) (int, bool) {
	if raw[i] == '-' {
		i++
	}
	end := digitsEnd(raw, i)
	integer := len(strings.TrimLeft(string(raw[i:end]), "0"))
	i = end
	fraction := 0
	if i < len(raw) && raw[i] == '.' {
		end = digitsEnd(raw, i+1)
		fraction, i = end-(i+1), end
	}
	exponent := 0
	if i < len(raw) && (raw[i] == 'e' || raw[i] == 'E') {
		exponent, i = jsonExponent(raw, i+1)
	}
	return i, integer+exponent <= maxNumericIntegerDigits && fraction-exponent <= maxNumericFractionDigits
}

// jsonExponent reads the exponent that starts at i, after the 'e', and
// returns it with the index after it. Past numeric's range its exact value is
// moot, so it is capped.
func jsonExponent(raw []byte, i int) (exponent, end int) {
	sign := 1
	if i < len(raw) && (raw[i] == '-' || raw[i] == '+') {
		if raw[i] == '-' {
			sign = -1
		}
		i++
	}
	end = digitsEnd(raw, i)
	for _, c := range raw[i:end] {
		exponent = min(exponent*10+int(c-'0'), 10*maxNumericIntegerDigits)
	}
	return sign * exponent, end
}

func digitsEnd(raw []byte, i int) int {
	for i < len(raw) && isDigit(raw[i]) {
		i++
	}
	return i
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
