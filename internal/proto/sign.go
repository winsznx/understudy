package proto

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	HeaderSignature = "X-Understudy-Signature"
	HeaderSprite    = "X-Understudy-Sprite"
	SignatureWindow = 300 * time.Second
)

var (
	ErrSignatureMalformed = errors.New("signature header malformed")
	ErrSignatureExpired   = errors.New("signature timestamp outside the allowed window")
	ErrSignatureMismatch  = errors.New("signature does not match")
)

func mac(key []byte, t int64, body []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(strconv.FormatInt(t, 10)))
	m.Write([]byte("."))
	m.Write(body)
	return m.Sum(nil)
}

// Sign returns the X-Understudy-Signature value for body at time now
// (PRD 16.2): t=<unix seconds>,v1=<hex HMAC-SHA256(key, t + "." + body)>.
func Sign(key, body []byte, now time.Time) string {
	t := now.Unix()
	return fmt.Sprintf("t=%d,v1=%s", t, hex.EncodeToString(mac(key, t, body)))
}

// Verify checks a signature header against body, rejecting timestamps more
// than SignatureWindow from now. Comparison is constant time.
func Verify(key, body []byte, header string, now time.Time) error {
	var t int64
	var sig []byte
	var haveT, haveSig bool
	for _, field := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(field), "=")
		if !ok {
			return ErrSignatureMalformed
		}
		switch k {
		case "t":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return ErrSignatureMalformed
			}
			t, haveT = n, true
		case "v1":
			b, err := hex.DecodeString(v)
			if err != nil {
				return ErrSignatureMalformed
			}
			sig, haveSig = b, true
		}
	}
	if !haveT || !haveSig {
		return ErrSignatureMalformed
	}
	skew := now.Sub(time.Unix(t, 0))
	if skew < 0 {
		skew = -skew
	}
	if skew > SignatureWindow {
		return ErrSignatureExpired
	}
	if !hmac.Equal(sig, mac(key, t, body)) {
		return ErrSignatureMismatch
	}
	return nil
}
