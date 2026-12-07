package manifest

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestUnencryptedManifestUnchanged(t *testing.T) {
	t.Parallel()
	m := sample()
	before, err := Encode(m)
	if err != nil {
		t.Fatal(err)
	}
	// Decoding and encoding again gives the same bytes, with null.
	got, err := Decode(m.SetID, before)
	if err != nil {
		t.Fatal(err)
	}
	after, err := Encode(got)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || !bytes.Contains(after, []byte(`"encryption": null`)) {
		t.Errorf("re-encoded manifest differs:\n%s\n%s", before, after)
	}
	if !got.Encryption.IsNone() || !got.Encryption.Known() || got.Encryption.Describe() != "none" {
		t.Errorf("encryption = %+v", got.Encryption)
	}
}

func TestAgeEncryptionRoundTrip(t *testing.T) {
	t.Parallel()
	m := sample()
	m.Encryption = AgeEncryption([]string{"age1aaa", "age1bbb"})
	data, err := Encode(m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"encryption": {`) || !strings.Contains(string(data), `"method": "age"`) {
		t.Errorf("encoded:\n%s", data)
	}
	var raw struct {
		Encryption encryptionJSON `json:"encryption"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if raw.Encryption.Method != "age" || !reflect.DeepEqual(raw.Encryption.Recipients, []string{"age1aaa", "age1bbb"}) {
		t.Errorf("encryption JSON = %+v", raw.Encryption)
	}
	got, err := Decode(m.SetID, data)
	if err != nil {
		t.Fatal(err)
	}
	e := got.Encryption
	if e.IsNone() || !e.Known() || e.Method != EncryptionAge || !reflect.DeepEqual(e.Recipients, []string{"age1aaa", "age1bbb"}) || e.Describe() != "age" {
		t.Errorf("decoded encryption = %+v", e)
	}
}

func TestUnknownEncryption(t *testing.T) {
	t.Parallel()
	for value, method := range map[string]string{
		`{"method": "other"}`:                   "other",
		`{"method": "age"}`:                     "age",
		`{"method": "age", "recipients": [""]}`: "age",
		`"age"`:                                 "",
		`{"scheme": "age"}`:                     "",
	} {
		data := []byte(`{"format_version": 1, "status": "complete", "encryption": ` + value + `}`)
		m, err := Decode("s", data)
		if err != nil {
			t.Fatalf("%s: %v", value, err)
		}
		e := m.Encryption
		if e.IsNone() || e.Known() || e.Describe() != "unknown" {
			t.Errorf("%s: IsNone=%t Known=%t Describe=%s", value, e.IsNone(), e.Known(), e.Describe())
		}
		if e.MethodName() != method {
			t.Errorf("%s: MethodName = %q, want %q", value, e.MethodName(), method)
		}
		out, err := json.Marshal(e)
		var want bytes.Buffer
		_ = json.Compact(&want, []byte(value))
		if err != nil || string(out) != want.String() {
			t.Errorf("%s: re-encoded as %s (%v)", value, out, err)
		}
	}
}
