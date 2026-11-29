package proto

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSignVerify(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	body := []byte(`{"seq":1}`)
	now := time.Unix(1_800_000_000, 0)
	header := Sign(key, body, now)

	tests := []struct {
		name    string
		key     []byte
		body    []byte
		header  string
		now     time.Time
		wantErr error
	}{
		{"valid", key, body, header, now, nil},
		{"valid at edge of window", key, body, header, now.Add(SignatureWindow), nil},
		{"expired", key, body, header, now.Add(SignatureWindow + time.Second), ErrSignatureExpired},
		{"from the future", key, body, header, now.Add(-SignatureWindow - time.Second), ErrSignatureExpired},
		{"wrong key", []byte("another-key-another-key-another-k"), body, header, now, ErrSignatureMismatch},
		{"tampered body", key, []byte(`{"seq":2}`), header, now, ErrSignatureMismatch},
		{"missing v1", key, body, "t=1800000000", now, ErrSignatureMalformed},
		{"missing t", key, body, "v1=00", now, ErrSignatureMalformed},
		{"bad hex", key, body, "t=1800000000,v1=zz", now, ErrSignatureMalformed},
		{"garbage", key, body, "nonsense", now, ErrSignatureMalformed},
		{"empty", key, body, "", now, ErrSignatureMalformed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := Verify(tc.key, tc.body, tc.header, tc.now)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Verify() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestSignFormat(t *testing.T) {
	h := Sign([]byte("k"), []byte("b"), time.Unix(42, 0))
	if !strings.HasPrefix(h, "t=42,v1=") || len(h) != len("t=42,v1=")+64 {
		t.Fatalf("unexpected header %q", h)
	}
}
