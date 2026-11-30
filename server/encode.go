package server

import (
	"encoding/base64"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/uponusolutions/deltasmtp"
	"github.com/uponusolutions/deltasmtp/internal/parse"
)

// parseDeliverByArgument parses the BY argument (RFC 2852 section 4), nil if
// it is malformed.
func parseDeliverByArgument(arg string) *deltasmtp.DeliverByOptions {
	secondsStr, modeStr, ok := strings.Cut(arg, ";")
	if !ok {
		return nil
	}
	modeStr, traceValue := strings.CutSuffix(modeStr, "T")
	if modeStr != string(deltasmtp.DeliverByNotify) && modeStr != string(deltasmtp.DeliverByReturn) {
		return nil
	}
	modeValue := deltasmtp.DeliverByMode(modeStr)
	secondsValue, err := strconv.Atoi(secondsStr)
	if err != nil ||
		(modeValue == deltasmtp.DeliverByReturn && (secondsValue < 1 || secondsValue > 999999999)) ||
		(modeValue == deltasmtp.DeliverByNotify && (secondsValue < -999999999 || secondsValue > 999999999)) {
		return nil
	}
	return &deltasmtp.DeliverByOptions{
		Seconds: secondsValue,
		Mode:    modeValue,
		Trace:   traceValue,
	}
}

// decodeSASLResponse decodes a base64 SASL response, "=" is the empty initial
// response (RFC 4954 section 4).
func decodeSASLResponse(s string) ([]byte, error) {
	if s == "=" {
		return []byte{}, nil
	}
	return base64.StdEncoding.DecodeString(s)
}

// decodeXtext decodes the xtext form of RFC 3461 section 4: every hexchar
// "+" 2(HEXDIG upper case) is an octet, e.g. "+C3+A4" is "ä". Any other
// character has to be an xchar, a printable ASCII character but "+" and "=".
func decodeXtext(val string) (string, error) {
	hexchars := false
	for i := range len(val) {
		switch ch := val[i]; {
		case ch == '+':
			hexchars = true
		case ch < '!' || ch > '~' || ch == '=':
			return "", errors.New("illegal xchar in " + strconv.Quote(val))
		default: // an xchar
		}
	}
	if !hexchars {
		return val, nil
	}

	b := make([]byte, 0, len(val))
	for i := 0; i < len(val); i++ {
		if val[i] != '+' {
			b = append(b, val[i])
			continue
		}
		if i+2 >= len(val) {
			return "", errors.New("incomplete hexchar")
		}
		hi, okHi := upperHexValue(val[i+1])
		lo, okLo := upperHexValue(val[i+2])
		if !okHi || !okLo {
			return "", errors.New("malformed hexchar " + val[i:i+3])
		}
		b = append(b, hi<<4|lo)
		i += 2
	}
	return string(b), nil
}

// upperHexValue returns the value of the upper case hex digit ch.
func upperHexValue(ch byte) (byte, bool) {
	switch {
	case '0' <= ch && ch <= '9':
		return ch - '0', true
	case 'A' <= ch && ch <= 'F':
		return ch - 'A' + 10, true
	}
	return 0, false
}

// This regexp matches 'EmbeddedUnicodeChar' token defined in
// https://datatracker.ietf.org/doc/html/rfc6533.html#section-3
// however it is intentionally relaxed by requiring only '\x{HEX}' to be
// present.  It also matches disallowed characters in QCHAR and QUCHAR defined
// in above.
// So it allows us to detect malformed values and report them appropriately.
var eUOrDCharRe = regexp.MustCompile(`\\x[{][0-9A-F]+[}]|[[:cntrl:] \\+=]`)

// decodeUTF8AddrXtext decodes the utf-8-addr-xtext or the utf-8-addr-unitext form.
func decodeUTF8AddrXtext(val string) (string, error) {
	var replaceErr error
	decoded := eUOrDCharRe.ReplaceAllStringFunc(val, func(match string) string {
		if len(match) == 1 {
			replaceErr = errors.New("disallowed character:" + match)
			return ""
		}

		hexpoint := match[3 : len(match)-1]
		char, err := strconv.ParseUint(hexpoint, 16, 21)
		if err != nil {
			replaceErr = err
			return ""
		}
		var valid bool
		switch len(hexpoint) {
		case 2:
			// all xtext-specials
			valid = 0x01 <= char && char <= 0x09 ||
				0x10 <= char && char <= 0x19 ||
				char == 0x20 || char == 0x2B || char == 0x3D || char == 0x7F ||
				// the other 2-digit forms
				char == 0x5C || 0x80 <= char && char <= 0xFF
		case 3:
			valid = 0x100 <= char && char <= 0xFFF
		case 4: // excluding surrogates
			valid = 0x1000 <= char && char <= 0xD7FF || 0xE000 <= char && char <= 0xFFFF
		case 5:
			valid = 0x1_0000 <= char && char <= 0xF_FFFF
		case 6:
			valid = 0x10_0000 <= char && char <= 0x10_FFFF
		default: // the other invalid forms
		}
		if !valid {
			replaceErr = errors.New("illegal hexpoint:" + hexpoint)
			return ""
		}

		return string(rune(char))
	})
	if replaceErr != nil {
		return "", replaceErr
	}

	return decoded, nil
}

func decodeTypedAddress(val string) (deltasmtp.DSNAddressType, string, error) {
	aType, aAddr, ok := strings.Cut(val, ";")
	if !ok || aType == "" || aAddr == "" {
		return "", "", errors.New("bad address")
	}
	aType = strings.ToUpper(aType)

	var err error
	switch deltasmtp.DSNAddressType(aType) {
	case deltasmtp.DSNAddressTypeRFC822:
		aAddr, err = decodeXtext(aAddr)
		if err == nil && !parse.IsPrintableASCII(aAddr) {
			err = errors.New("illegal address:" + aAddr)
		}
	case deltasmtp.DSNAddressTypeUTF8:
		aAddr, err = decodeUTF8AddrXtext(aAddr)
	default:
		err = errors.New("unknown address type:" + aType)
	}
	if err != nil {
		return "", "", err
	}

	return deltasmtp.DSNAddressType(aType), aAddr, nil
}
