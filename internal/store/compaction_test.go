package store

import (
	"testing"
	"time"
)

// The compaction setting of a global and of a team entry: off by default,
// stored at create, changed by its setter alone.
func TestModelCompaction(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	team := newTeam(t, s, "Payments")
	otherTeam := newTeam(t, s, "Platform")
	at, later := t0.Add(time.Hour), t0.Add(2*time.Hour)

	// entry is one kind of entry: its create, read, setter and window setter.
	type entry struct {
		name   string
		create func(name string, on bool) (id string, got bool, err error)
		read   func(t *testing.T, id string) (on bool, updatedAt time.Time)
		set    func(id string, on bool, at time.Time) (bool, error)
		window func(id string, at time.Time) (bool, error)
	}
	for _, e := range []entry{
		{
			name: "global",
			create: func(name string, on bool) (string, bool, error) {
				m, err := s.CreateLLMModel(ctx, LLMModel{Name: name, Provider: "anthropic", Model: "sonnet", Compaction: on}, t0)
				return m.ID, m.Compaction, err
			},
			read: func(t *testing.T, id string) (bool, time.Time) {
				t.Helper()
				all, err := s.LLMModels(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for _, m := range all {
					if m.ID == id {
						return m.Compaction, m.UpdatedAt
					}
				}
				t.Fatalf("no global entry %s", id)
				return false, time.Time{}
			},
			set: func(id string, on bool, at time.Time) (bool, error) {
				return s.SetLLMModelCompaction(ctx, id, on, at)
			},
			window: func(id string, at time.Time) (bool, error) {
				return s.SetLLMModelWindow(ctx, id, 200_000, 16_000, at)
			},
		},
		{
			name: "team",
			create: func(name string, on bool) (string, bool, error) {
				m, err := s.CreateTeamModel(ctx, TeamModel{TeamID: team, Name: name, Provider: "anthropic", Model: "sonnet", Compaction: on}, t0)
				return m.ID, m.Compaction, err
			},
			read: func(t *testing.T, id string) (bool, time.Time) {
				t.Helper()
				m, ok := teamModelByID(t, s, team, id)
				if !ok {
					t.Fatalf("no team entry %s", id)
				}
				return m.Compaction, m.UpdatedAt
			},
			set: func(id string, on bool, at time.Time) (bool, error) {
				return s.SetTeamModelCompaction(ctx, team, id, on, at)
			},
			window: func(id string, at time.Time) (bool, error) {
				return s.SetTeamModelWindow(ctx, team, id, 200_000, 16_000, at)
			},
		},
	} {
		t.Run(e.name, func(t *testing.T) {
			off, got, err := e.create("Off", false)
			if err != nil {
				t.Fatal(err)
			}
			if read, _ := e.read(t, off); got || read {
				t.Errorf("default: created %v, read %v; want false", got, read)
			}
			on, got, err := e.create("On", true)
			if err != nil {
				t.Fatal(err)
			}
			if read, _ := e.read(t, on); !got || !read {
				t.Errorf("create with true: created %v, read %v; want true", got, read)
			}
			for _, step := range []struct {
				on bool
				at time.Time
			}{{true, at}, {false, later}} {
				if found, err := e.set(off, step.on, step.at); err != nil || !found {
					t.Fatalf("set %v = %v, %v", step.on, found, err)
				}
				if read, updated := e.read(t, off); read != step.on || !updated.Equal(step.at) {
					t.Errorf("after set %v = %v, updated at %v; want %v at %v", step.on, read, updated, step.on, step.at)
				}
			}
			if found, err := e.window(on, at); err != nil || !found {
				t.Fatalf("set window = %v, %v", found, err)
			}
			if read, _ := e.read(t, on); !read {
				t.Error("setting the window turned compaction off")
			}
			if found, err := e.set("no-such-id", true, at); err != nil || found {
				t.Errorf("missing entry = %v, %v; want false, nil", found, err)
			}
		})
	}

	t.Run("another team", func(t *testing.T) {
		m, err := s.CreateTeamModel(ctx, TeamModel{TeamID: team, Name: "Ours", Provider: "openai", Model: "gpt"}, t0)
		if err != nil {
			t.Fatal(err)
		}
		if found, err := s.SetTeamModelCompaction(ctx, otherTeam, m.ID, true, at); err != nil || found {
			t.Errorf("another team's entry = %v, %v; want false, nil", found, err)
		}
		if got, ok := teamModelByID(t, s, team, m.ID); !ok || got.Compaction || !got.UpdatedAt.Equal(t0) {
			t.Errorf("entry after = %+v, %v; want it unchanged", got, ok)
		}
	})
}
