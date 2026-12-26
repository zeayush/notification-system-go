package tracking_test

import (
	"bytes"
	"encoding/base64"
	"image/gif"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/zeayush/notification-system-go/internal/tracking"
)

func key(b byte) []byte { return bytes.Repeat([]byte{b}, tracking.KeySize) }

func signer(t testing.TB, active byte, kids ...byte) *tracking.Signer {
	t.Helper()
	keys := map[byte][]byte{}
	for _, k := range kids {
		keys[k] = key(k)
	}
	s, err := tracking.NewSigner(keys, active)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTokenRoundTripPerPurpose(t *testing.T) {
	t.Parallel()
	s := signer(t, 1, 1)
	id := uuid.Must(uuid.NewV7())
	for _, p := range []tracking.Purpose{tracking.PurposeOpen, tracking.PurposeClick, tracking.PurposeUnsubscribe, tracking.PurposePushReceipt} {
		got, err := s.Verify(p, s.Token(p, id))
		if err != nil || got != id {
			t.Errorf("purpose %c: %v, %v", p, got, err)
		}
	}
}

// A16: a token for one purpose is useless for another.
func TestTokenPurposeSeparation(t *testing.T) {
	t.Parallel()
	s := signer(t, 1, 1)
	open := s.Token(tracking.PurposeOpen, uuid.Must(uuid.NewV7()))
	if _, err := s.Verify(tracking.PurposeUnsubscribe, open); err == nil {
		t.Fatal("an open token verified as an unsubscribe token")
	}
}

func TestTokenTamperingIsRejected(t *testing.T) {
	t.Parallel()
	s := signer(t, 1, 1)
	tok := s.Token(tracking.PurposeClick, uuid.Must(uuid.NewV7()))
	raw, _ := base64.RawURLEncoding.DecodeString(tok)
	for i := range raw {
		b := bytes.Clone(raw)
		b[i] ^= 0x01
		if _, err := s.Verify(tracking.PurposeClick, base64.RawURLEncoding.EncodeToString(b)); err == nil {
			t.Errorf("flipping byte %d was accepted", i)
		}
	}
	for _, bad := range []string{tok[:len(tok)-1], tok + "A", "", "not a token"} {
		if _, err := s.Verify(tracking.PurposeClick, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestKeyRotation(t *testing.T) {
	t.Parallel()
	id := uuid.Must(uuid.NewV7())
	old := signer(t, 1, 1).Token(tracking.PurposeOpen, id)
	if got, err := signer(t, 2, 1, 2).Verify(tracking.PurposeOpen, old); err != nil || got != id {
		t.Fatalf("old token after rotation: %v, %v", got, err)
	}
	if _, err := signer(t, 2, 2).Verify(tracking.PurposeOpen, old); err == nil {
		t.Fatal("a token signed with a dropped key verified")
	}
}

func TestNewSignerRejectsBadKeys(t *testing.T) {
	t.Parallel()
	if _, err := tracking.NewSigner(map[byte][]byte{1: []byte("short")}, 1); err == nil {
		t.Error("a short key was accepted")
	}
	if _, err := tracking.NewSigner(map[byte][]byte{1: key(1)}, 2); err == nil {
		t.Error("an unknown active key was accepted")
	}
}

func TestLinkSig(t *testing.T) {
	t.Parallel()
	s := signer(t, 1, 1)
	id := uuid.Must(uuid.NewV7())
	target := "https://example.com/booking?id=R1&x=y"
	sig := s.LinkSig(id, target)
	if !s.VerifyLink(id, target, sig) {
		t.Fatal("valid link signature rejected")
	}
	if s.VerifyLink(id, "https://evil.example/", sig) || s.VerifyLink(uuid.Must(uuid.NewV7()), target, sig) || s.VerifyLink(id, target, sig[:5]) {
		t.Fatal("a signature verified for another target, delivery or truncated")
	}
}

func FuzzVerify(f *testing.F) {
	s := signer(f, 1, 1)
	f.Add(s.Token(tracking.PurposeOpen, uuid.Must(uuid.NewV7())))
	f.Add("")
	f.Add("AAAA")
	f.Fuzz(func(t *testing.T, token string) {
		id, err := s.Verify(tracking.PurposeOpen, token)
		if err == nil && s.Token(tracking.PurposeOpen, id) != token {
			t.Fatalf("accepted a token that this signer didn't make: %q", token)
		}
	})
}

func track(href string) (string, bool) { return "https://t.example/c?u=" + href, true }

func TestRewriteLinks(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, in, want string }{
		{"plain", `<p><a href="https://x.example/a">A</a></p>`, `<p><a href="https://t.example/c?u=https://x.example/a">A</a></p>`},
		{
			"entities round-trip", `<a href="https://x.example/?a=1&amp;b=2" class=btn>B</a>`,
			`<a href="https://t.example/c?u=https://x.example/?a=1&amp;b=2" class="btn">B</a>`,
		},
		{"mailto untouched", `<a href="mailto:a@b.co">m</a>`, `<a href="mailto:a@b.co">m</a>`},
		{"anchor untouched", `<a href="#top">t</a>`, `<a href="#top">t</a>`},
		{"relative untouched", `<a href="/x">r</a>`, `<a href="/x">r</a>`},
		{"notrack respected", `<a data-notrack href="https://x.example">n</a>`, `<a data-notrack href="https://x.example">n</a>`},
		{
			"outlook comment byte-identical", `<!--[if mso]><table><tr><td><![endif]--><A HREF='https://x.example'>o</A>`,
			`<!--[if mso]><table><tr><td><![endif]--><a href="https://t.example/c?u=https://x.example">o</A>`,
		},
	}
	for _, tt := range tests {
		got, err := tracking.RewriteLinks(tt.in, track)
		if err != nil || got != tt.want {
			t.Errorf("%s:\n got %s\nwant %s (%v)", tt.name, got, tt.want, err)
		}
	}
}

func TestRewriteLinksSkipsWhenFnDeclines(t *testing.T) {
	t.Parallel()
	in := `<a href="https://x.example/unsubscribe">u</a>`
	got, _ := tracking.RewriteLinks(in, func(string) (string, bool) { return "", false })
	if got != in {
		t.Fatalf("got %s", got)
	}
}

// The tokenizer lower-cases names and decodes entities in the buffer Raw points
// into, so tags that aren't rewritten must be copied before they are parsed.
func TestRewriteLinks_UntouchedTagsKeepTheirBytes(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		`<img src="https://cdn.example/i?a=1&amp;b=2&amp;c=3" alt="Q&amp;A">`,
		`<TABLE CellPadding="0"><TR><TD>x</TD></TR></TABLE>`,
		`<A HREF="mailto:a@b.example?subject=x&amp;body=y">mail</A>`,
	} {
		got, err := tracking.RewriteLinks(in, func(string) (string, bool) { return "https://t.example", true })
		if err != nil || got != in {
			t.Errorf("RewriteLinks changed a tag it shouldn't (err %v):\n in %s\nout %s", err, in, got)
		}
	}
}

func FuzzRewriteLinksIdentity(f *testing.F) {
	f.Add(`<html><body><a href="https://x">x</a><!--[if mso]>y<![endif]--></body></html>`)
	f.Add(`<a hre`)
	f.Fuzz(func(t *testing.T, in string) {
		got, err := tracking.RewriteLinks(in, func(string) (string, bool) { return "", false })
		if err == nil && got != in {
			t.Fatalf("identity rewrite changed the input:\n in %q\nout %q", in, got)
		}
	})
}

func TestInjectPixel(t *testing.T) {
	t.Parallel()
	got := tracking.InjectPixel(`<html><BODY>hi</BODY></html>`, "https://t.example/o/x.gif")
	if !strings.Contains(got, `hi<img src="https://t.example/o/x.gif"`) || !strings.HasSuffix(got, `</BODY></html>`) {
		t.Errorf("before </BODY>: %s", got)
	}
	if got := tracking.InjectPixel(`<p>hi</p>`, "u"); !strings.HasPrefix(got, `<p>hi</p><img src="u"`) {
		t.Errorf("appended: %s", got)
	}
}

func TestGIF(t *testing.T) {
	t.Parallel()
	if len(tracking.GIF) != 43 {
		t.Fatalf("GIF is %d bytes; want 43", len(tracking.GIF))
	}
	img, err := gif.Decode(bytes.NewReader(tracking.GIF))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 1 || b.Dy() != 1 {
		t.Fatalf("GIF is %dx%d", b.Dx(), b.Dy())
	}
}
