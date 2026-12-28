package node

import (
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"
)

// Rozmowa z samym sobą idzie przez net.Pipe bez bufora: prośba o pechowej
// długości blokowała obie strony aż do limitu czasu.
func TestExchange(t *testing.T) {
	for i := range 5000 {
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			var s string
			json.NewDecoder(b).Decode(&s)
			json.NewEncoder(b).Encode(reply{Text: s})
		}()
		in := strings.Repeat("x", i)
		r, err := exchange(a, in, time.Second)
		a.Close()
		if err != nil || r.Text != in {
			t.Fatalf("długość %d: %v", i, err)
		}
	}
}
