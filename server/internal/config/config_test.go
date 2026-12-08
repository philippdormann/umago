package config

import (
	"reflect"
	"testing"
)

func TestParsePropKeys(t *testing.T) {
	got, err := ParsePropKeys("plan, meta.src ,plan,, seats")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"plan", "meta.src", "seats"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("keys: %v, want %v", got, want)
	}
	for _, bad := range []string{"", " , ", "a\x01b"} {
		if _, err := ParsePropKeys(bad); err == nil {
			t.Fatalf("ParsePropKeys(%q): want error", bad)
		}
	}
}

func TestLoadPropsEnv(t *testing.T) {
	t.Setenv("UMAGO_PROPS_MAX_BYTES", "4096")
	t.Setenv("UMAGO_PROPS_ALLOWED_KEYS", "plan,meta.src")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.PropsMaxBytes != 4096 || !reflect.DeepEqual(c.PropsAllowedKeys, []string{"plan", "meta.src"}) {
		t.Fatalf("props config: %d %v", c.PropsMaxBytes, c.PropsAllowedKeys)
	}

	t.Setenv("UMAGO_PROPS_MAX_BYTES", "0")
	if _, err := Load(); err == nil {
		t.Fatal("UMAGO_PROPS_MAX_BYTES=0: want error")
	}
}
