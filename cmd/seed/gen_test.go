package main

import (
	"math"
	"reflect"
	"strings"
	"testing"
)

func TestProfileIsDeterministic(t *testing.T) {
	t.Parallel()
	g := gen{seed: 42, prefix: "seed_", mix: defaultMix()}
	for _, i := range []int{0, 1, 999_999} {
		if a, b := g.profile(i), g.profile(i); !reflect.DeepEqual(a, b) {
			t.Fatalf("profile(%d) differs between calls:\n%+v\n%+v", i, a, b)
		}
	}
	other := gen{seed: 43, prefix: "seed_", mix: defaultMix()}
	same := 0
	for i := range 1000 {
		if reflect.DeepEqual(g.profile(i), other.profile(i)) {
			same++
		}
	}
	if same > 900 {
		t.Fatalf("seeds 42 and 43 agree on %d of 1000 profiles", same)
	}
}

func TestProfileMix(t *testing.T) {
	t.Parallel()
	const n = 100_000
	g := gen{seed: 7, prefix: "u_", mix: defaultMix()}
	var email, phone, withDevices, devices, dead, optE, optP, supp int
	cities := map[string]int{}
	ids := map[string]bool{}
	for i := range n {
		p := g.profile(i)
		if ids[p.ID] {
			t.Fatalf("duplicate ID %s", p.ID)
		}
		ids[p.ID] = true
		if p.Email != "" {
			email++
			if p.Email != strings.ToLower(p.Email) {
				t.Fatalf("email %q is not lower case (the store keeps them lower-cased)", p.Email)
			}
		}
		if p.Suppressed {
			supp++
			if p.Email == "" {
				t.Fatalf("%s is suppressed without an email", p.ID)
			}
		}
		if p.Phone != "" {
			phone++
			if len(p.Phone) != 13 || !strings.HasPrefix(p.Phone, "+9198") {
				t.Fatalf("phone %q is not +91 98xxxxxxxx", p.Phone)
			}
		}
		if len(p.Devices) > 0 {
			withDevices++
		}
		for _, d := range p.Devices {
			devices++
			if strings.HasPrefix(d.Token, "dead-") {
				dead++
			}
		}
		if p.OptOutEmail {
			optE++
		}
		if p.OptOutPush {
			optP++
		}
		cities[p.Attrs["city"]]++
	}
	near := func(name string, got int, of int, want float64) {
		t.Helper()
		share := float64(got) / float64(of)
		if math.Abs(share-want) > 0.01 {
			t.Errorf("%s: %.3f, want %.2f ± 0.01", name, share, want)
		}
	}
	near("email", email, n, 0.85)
	near("phone", phone, n, 0.60)
	near("devices", withDevices, n, 0.30)
	near("dead tokens", dead, devices, 0.01)
	near("opt-out email", optE, n, 0.10)
	near("opt-out push", optP, n, 0.03)
	near("suppressed", supp, email, 0.01)
	if cities["BLR"] < cities["GOI"]*5 {
		t.Errorf("city skew lost: BLR %d, GOI %d", cities["BLR"], cities["GOI"])
	}
	if len(cities) != 8 {
		t.Errorf("%d cities, want 8", len(cities))
	}
}

func TestMixValidate(t *testing.T) {
	t.Parallel()
	m := defaultMix()
	m.Phone = 1.5
	if m.validate() == nil {
		t.Fatal("phone 1.5 accepted")
	}
}
