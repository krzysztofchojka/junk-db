package state

import "testing"

func TestSpare(t *testing.T) {
	d := DB{Primary: "a", Members: []string{"a", "b", "c"}, Spare: []string{"c"}}
	if !d.Confirms("b") || d.Confirms("c") || d.Confirms("x") || d.Alone() {
		t.Fatal("zapasowa", d)
	}
	s := State{DBs: map[string]DB{"db": d}}
	s.Forget("b")
	if !s.DBs["db"].Alone() {
		t.Fatal("zapasowa liczy się jako potwierdzająca")
	}
	s.Forget("c")
	if x := s.DBs["db"]; len(x.Spare) != 0 || len(d.Spare) != 1 {
		t.Fatal("usunięty serwer został na liście", x)
	}
}
