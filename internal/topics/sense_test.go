// SPDX-License-Identifier: AGPL-3.0-or-later

package topics

import (
	"math"
	"strings"
	"testing"
	"testing/quick"
)

func TestSensePutsLikeStoriesTogether(t *testing.T) {
	t.Parallel()
	net, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	malware := net.Sense("Ransomware gang exploits firewall flaw", "Attackers broke into company networks through an unpatched vulnerability.")
	phishing := net.Sense("Phishing kit steals passwords from bank customers", "Researchers say the hackers sold stolen credentials online.")
	cake := net.Sense("A lemon cake for Sunday afternoon", "Beat the butter and sugar, then fold in the flour and bake.")
	if near, far := malware.Toward(phishing, Sense{}), malware.Toward(cake, Sense{}); near < far+0.3 {
		t.Errorf("two security stories are %.2f alike, and one is %.2f like a recipe", near, far)
	}
	if net.Sense("", "") != (Sense{}) {
		t.Error("nothing has a sense")
	}
}

func TestSenseKeepsItsPlaceInSmallForm(t *testing.T) {
	t.Parallel()
	net, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	s := net.Sense("New telescope finds water on a distant planet", "Astronomers looked at its light.")
	text := s.String()
	back, ok := ParseSense(text)
	if !ok || back.Toward(s, Sense{}) < 0.999 {
		t.Fatalf("%q came back as %v", text, back)
	}
	if len(text) > 90 {
		t.Errorf("%d bytes", len(text))
	}
	_, data, _ := strings.Cut(text, ":")
	for _, bad := range []string{"", ":", data, "00000000:" + data, text[:20], text + "AAAA", edition() + ":!!!!", edition() + ":" + strings.Repeat("A", 67), strings.Repeat("x", 1<<16)} {
		if s, ok := ParseSense(bad); ok || s != (Sense{}) {
			t.Errorf("read %.40q", bad)
		}
	}
	if (Sense{}).String() != "" {
		t.Error("an empty sense was written")
	}
}

func TestSenseLikenessProperties(t *testing.T) {
	t.Parallel()
	like := func(a, b, m Sense) bool {
		// Any numbers a net could give.
		for _, s := range []*Sense{&a, &b, &m} {
			for i := range s {
				s[i] = float32(math.Tanh(float64(s[i])))
			}
		}
		v := a.Toward(b, m)
		return v >= -1.0001 && v <= 1.0001 && math.Abs(v-b.Toward(a, m)) < 1e-9 && math.Abs(Middle([]Sense{a, a}).Toward(a, m)-a.Toward(a, m)) < 1e-3
	}
	if err := quick.Check(like, nil); err != nil {
		t.Error(err)
	}
	if v := (Sense{1}).Toward(Sense{1}, Sense{1}); v != 0 {
		t.Errorf("a source at the middle is %v like itself", v)
	}
}
