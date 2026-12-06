package wire

import (
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"
)

type vectorEvent struct {
	Name      string `json:"name"`
	Event     string `json:"event"`
	Signature string `json:"signature"`
	ID        string `json:"id"`
	Valid     bool   `json:"valid"`
}

func (e vectorEvent) env() Envelope { return Envelope{Payload: e.Event, Signature: e.Signature} }

type checkpointVectors struct {
	Group  string        `json:"group"`
	Events []vectorEvent `json:"events"`
	State  struct {
		Settings GroupSettings `json:"settings"`
	} `json:"state"`
	Overflow []struct {
		Name     string        `json:"name"`
		Member   string        `json:"member"`
		Events   []vectorEvent `json:"events"`
		Overflow bool          `json:"overflow"`
		Day      string        `json:"day"`
	} `json:"overflow"`
	Checkpoint struct {
		Watermarks map[string]int64 `json:"watermarks"`
		Document   string           `json:"document"`
		State      string           `json:"state"`
		CoveredIDs []string         `json:"coveredIds"`
		Covered    string           `json:"covered"`
		Event      vectorEvent      `json:"event"`
	} `json:"checkpoint"`
	Lines []struct {
		Name        string           `json:"name"`
		Checkpoints []vectorEvent    `json:"checkpoints"`
		Lines       map[string]int64 `json:"lines"`
		Selected    string           `json:"selected"`
		Proofs      []struct {
			Kind string   `json:"kind"`
			IDs  []string `json:"ids"`
		} `json:"proofs"`
	} `json:"lines"`
}

func readCheckpointVectors(t *testing.T) (checkpointVectors, []Envelope) {
	var v checkpointVectors
	readVectors(t, "msfp/v0/groups.json", &v)
	var valid []Envelope
	for _, e := range v.Events {
		if e.Valid {
			valid = append(valid, e.env())
		}
	}
	return v, valid
}

func TestOverflowVectors(t *testing.T) {
	v, _ := readCheckpointVectors(t)
	if len(v.Overflow) == 0 {
		t.Fatal("no overflow cases")
	}
	for _, c := range v.Overflow {
		var envs []Envelope
		for _, e := range c.Events {
			envs = append(envs, e.env())
		}
		day, ok := OverflowDay(v.Group, c.Member, envs)
		got := ""
		if ok {
			got = time.Unix(day, 0).UTC().Format(time.DateOnly)
		}
		if ok != c.Overflow || got != c.Day {
			t.Errorf("%s: overflow %v on %q, want %v on %q", c.Name, ok, got, c.Overflow, c.Day)
		}
	}
}

func TestLinesVectors(t *testing.T) {
	v, valid := readCheckpointVectors(t)
	for _, c := range v.Lines {
		envs := slices.Clone(valid)
		for _, e := range c.Checkpoints {
			envs = append(envs, e.env())
		}
		cps := Checkpoints(v.Group, envs)
		if got := Lines(cps); !maps.Equal(got, c.Lines) {
			t.Errorf("%s: lines %v, want %v", c.Name, got, c.Lines)
		}
		if sel, _ := Selected(cps); sel.ID != c.Selected {
			t.Errorf("%s: selected %s, want %s", c.Name, sel.ID, c.Selected)
		}
		proofs := OwnerProofs(cps)
		if len(proofs) != len(c.Proofs) {
			t.Errorf("%s: %d proofs, want %d", c.Name, len(proofs), len(c.Proofs))
			continue
		}
		for i, p := range proofs {
			if p.Kind != c.Proofs[i].Kind || !slices.Equal(p.IDs[:], c.Proofs[i].IDs) {
				t.Errorf("%s: proof %v, want %v", c.Name, p, c.Proofs[i])
			}
		}
	}
}

// The vectors' checkpoint: its hashes, its document as the state of the
// valid events gives it, and a replay from it that gives that state again.
func TestCheckpointVector(t *testing.T) {
	v, valid := readCheckpointVectors(t)
	c := v.Checkpoint
	doc := []byte(c.Document)
	if StateHash(doc) != c.State {
		t.Errorf("state %s, want %s", StateHash(doc), c.State)
	}
	if CoveredHash(c.CoveredIDs) != c.Covered {
		t.Errorf("covered %s, want %s", CoveredHash(c.CoveredIDs), c.Covered)
	}
	want, err := ReadStateDocument(doc)
	if err != nil {
		t.Fatal(err)
	}
	full, _ := ComputeGroup(v.Group, valid)
	b, err := full.Document(want.OwnerSeq)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ReadStateDocument(b)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("document\n%s\nwant\n%s", b, doc)
	}

	built, covered, err := CheckpointDocument(v.Group, valid, nil, c.Watermarks, want.OwnerSeq)
	if err != nil {
		t.Fatal(err)
	}
	if covered != c.Covered {
		t.Errorf("the builder's covered %s, want %s", covered, c.Covered)
	}
	if got, _ := ReadStateDocument(built); !reflect.DeepEqual(got, want) {
		t.Errorf("the builder's document\n%s\nwant\n%s", built, doc)
	}

	envs := append(slices.Clone(valid), c.Event.env())
	from, results := ComputeGroupFrom(v.Group, envs, doc)
	if from.selected != c.Event.ID {
		t.Fatalf("selected %q, want the checkpoint %s", from.selected, c.Event.ID)
	}
	if results[c.Event.ID].Verdict != Counted {
		t.Errorf("the checkpoint: %v %s", results[c.Event.ID].Verdict, results[c.Event.ID].Reason)
	}
	retired := 0
	for id, r := range results {
		if r.Verdict == Retired {
			retired++
			if r.Event.Seq > c.Watermarks[r.Event.Member] {
				t.Errorf("%s retired above its line", id)
			}
		}
	}
	if retired == 0 {
		t.Error("nothing retired")
	}
	same := func(name string, a, b any) {
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s from the checkpoint: %v, want %v", name, a, b)
		}
	}
	same("owner", from.Owner, full.Owner)
	same("heir", from.Heir, full.Heir)
	same("name", from.Name, full.Name)
	same("settings", from.Settings, full.Settings)
	same("settings of the vectors", from.Settings, v.State.Settings)
	same("banned", slices.Sorted(maps.Keys(from.Banned)), slices.Sorted(maps.Keys(full.Banned)))
	same("excluded", from.Excluded, full.Excluded)
	same("members", slices.Sorted(maps.Keys(from.Members)), slices.Sorted(maps.Keys(full.Members)))
	for id, m := range full.Members {
		f := from.Members[id]
		if f == nil {
			continue
		}
		name := m.Name
		if name == "E" {
			// Invited again after its second profile: the full replay names
			// it as the joined does; from a checkpoint, its latest profile
			// is in force (section 3.3).
			name = "E, again"
		}
		same("member "+id, [...]any{f.Key, f.Name, f.Admin, f.InvitedBy, f.Joined, f.EncryptionKey},
			[...]any{m.Key, name, m.Admin, m.InvitedBy, m.Joined, m.EncryptionKey})
		if id != from.Owner { // the owner's checkpoint is its next seq
			same("seq of "+id, from.Seq(id), full.Seq(id))
		}
	}
	// Without the document, the checkpoint changes nothing.
	plain, _ := ComputeGroupFrom(v.Group, envs, nil)
	same("members without the document", slices.Sorted(maps.Keys(plain.Members)), slices.Sorted(maps.Keys(full.Members)))
}
