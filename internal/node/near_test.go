package node

import (
	"testing"
	"time"
)

func TestNearest(t *testing.T) {
	const ms = time.Millisecond
	for _, x := range []struct {
		what string
		l    []copyOf
		want string
	}{
		{"brak kopii", nil, ""},
		{"daleka jest świeższa", []copyOf{{"usa", 111 * ms, 0}, {"gdansk", 35 * ms, 500}}, "gdansk"},
		{"tylko daleka", []copyOf{{"usa", 111 * ms, 9}}, "usa"},
		{"podobna odległość: świeższa", []copyOf{{"a", 1 * ms, 50}, {"b", 9 * ms, 3}}, "b"},
		{"nieznana odległość jest na końcu", []copyOf{{"x", time.Second, 0}, {"b", 30 * ms, 3}}, "b"},
	} {
		if g := nearest(x.l).id; g != x.want {
			t.Errorf("%s: %q zamiast %q", x.what, g, x.want)
		}
	}
	if closer(30*ms, 45*ms) || closer(1*ms, 15*ms) || !closer(35*ms, 111*ms) {
		t.Error("closer")
	}
}
