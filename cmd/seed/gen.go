package main

import (
	"fmt"
	"math/rand/v2"

	"github.com/google/uuid"
)

// mix is the share of users with each property (flags of the same names).
type mix struct {
	Email        float64 // have an email address
	Phone        float64 // have a phone number
	Devices      float64 // have one or two push devices
	Dead         float64 // of device tokens: start with "dead-" (the sink answers UNREGISTERED)
	OptOutEmail  float64 // opted out of marketing email
	OptOutPush   float64 // opted out of marketing push
	Suppressed   float64 // of email addresses: on the suppression list
	OptOutCatKey string  // the category the opt-outs apply to
}

func defaultMix() mix {
	return mix{
		Email: 0.85, Phone: 0.60, Devices: 0.30, Dead: 0.01,
		OptOutEmail: 0.10, OptOutPush: 0.03, Suppressed: 0.01, OptOutCatKey: "marketing",
	}
}

func (m mix) validate() error {
	for name, v := range map[string]float64{
		"email": m.Email, "phone": m.Phone, "devices": m.Devices, "dead": m.Dead,
		"optout-email": m.OptOutEmail, "optout-push": m.OptOutPush, "suppressed": m.Suppressed,
	} {
		if v < 0 || v > 1 {
			return fmt.Errorf("--%s must be in [0, 1], got %v", name, v)
		}
	}
	if m.OptOutCatKey == "" {
		return fmt.Errorf("--optout-category must not be empty")
	}
	return nil
}

// city codes with a skewed distribution: a few big cities, a long tail, so
// an attrs audience can be large or small.
var cities = []struct {
	code   string
	weight int
}{
	{"BLR", 30}, {"BOM", 20}, {"DEL", 15}, {"HYD", 10}, {"MAA", 8}, {"CCU", 7}, {"PNQ", 6}, {"GOI", 4},
}

var tiers = []string{"gold", "silver", "silver", "basic", "basic", "basic"} // 1:2:3

var platforms = []string{"android", "ios", "web"}

// devNamespace derives device IDs from their tokens, so the same seed gives
// the same rows.
var devNamespace = uuid.MustParse("6f1b8d3c-6a51-4c55-9d0e-6b7a1f2f0a10")

type device struct {
	ID       uuid.UUID
	Platform string
	Token    string
}

// profile is one generated user and everything that hangs off it.
type profile struct {
	ID          string
	Name        string
	Email       string // "" if none
	Phone       string // E.164, "" if none
	Attrs       map[string]string
	Devices     []device
	OptOutEmail bool
	OptOutPush  bool
	Suppressed  bool // Email is on the suppression list
}

// gen builds profile i from (seed, i) alone, so each table's COPY can
// regenerate the users it needs without holding the batch in memory, and
// the same seed always gives the same data.
type gen struct {
	seed   uint64
	prefix string
	mix    mix
}

func (g gen) profile(i int) profile {
	r := rand.New(rand.NewPCG(g.seed, splitmix64(uint64(i)))) //nolint:gosec // reproducible test data, not security
	p := profile{
		ID:    fmt.Sprintf("%s%07d", g.prefix, i),
		Name:  fmt.Sprintf("Guest %d", i),
		Attrs: map[string]string{"city": pickCity(r), "tier": tiers[r.IntN(len(tiers))]},
	}
	if r.Float64() < g.mix.Email {
		p.Email = fmt.Sprintf("%s%07d@example.com", g.prefix, i)
		p.Suppressed = r.Float64() < g.mix.Suppressed
	}
	if r.Float64() < g.mix.Phone {
		// +91 98xxxxxxxx: a valid Indian mobile range, unique per i < 10^8.
		p.Phone = fmt.Sprintf("+9198%08d", i)
	}
	if r.Float64() < g.mix.Devices {
		n := 1 + r.IntN(2)
		for k := range n {
			tok := fmt.Sprintf("seed-%d-%s-%d", g.seed, p.ID, k)
			if r.Float64() < g.mix.Dead {
				tok = "dead-" + tok
			}
			p.Devices = append(p.Devices, device{
				ID:       uuid.NewSHA1(devNamespace, []byte(tok)),
				Platform: platforms[r.IntN(len(platforms))],
				Token:    tok,
			})
		}
	}
	p.OptOutEmail = r.Float64() < g.mix.OptOutEmail
	p.OptOutPush = r.Float64() < g.mix.OptOutPush
	return p
}

func pickCity(r *rand.Rand) string {
	total := 0
	for _, c := range cities {
		total += c.weight
	}
	n := r.IntN(total)
	for _, c := range cities {
		if n < c.weight {
			return c.code
		}
		n -= c.weight
	}
	return cities[len(cities)-1].code
}

// splitmix64 scrambles i, so neighbouring users' generators don't start from
// neighbouring states.
func splitmix64(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}
