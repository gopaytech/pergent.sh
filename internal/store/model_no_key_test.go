package store

import (
	"bytes"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// 0066 only adds 2 columns with a default, so the previous release still
// inserts and reads models on the migrated database. This runs without a
// database.
func TestModelNoKeyMigrationOnlyAdds(t *testing.T) {
	b, err := os.ReadFile("migrations/0066_model_no_key.sql")
	if err != nil {
		t.Fatal(err)
	}
	var sql strings.Builder
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			sql.WriteString(line + "\n")
		}
	}
	for _, bad := range []string{`(?i)\bDROP\b`, `(?i)\bRENAME\b`, `(?i)\bUPDATE\b`, `(?i)\bDELETE\b`, `(?i)\bALTER\s+COLUMN\b`, `(?i)\bCHECK\b`} {
		if regexp.MustCompile(bad).MatchString(sql.String()) {
			t.Errorf("migration 0066 matches %s; it may only add", bad)
		}
	}
	adds := regexp.MustCompile(`(?i)ADD COLUMN no_key boolean NOT NULL DEFAULT false`).FindAllString(sql.String(), -1)
	if len(adds) != 2 {
		t.Errorf("want no_key added to llm_models and team_models with DEFAULT false, got %v", adds)
	}
}

// A no-key entry stores no key. A key on update clears the no-key mark; the
// no-key update drops the key, sets the mark and the base URL in one go, and
// clears an auth mark. Global and team entries follow the same rules.
func TestModelNoKey(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	team := newTeam(t, s, "Payments")

	t.Run("global", func(t *testing.T) {
		m, err := s.CreateLLMModel(ctx, LLMModel{Name: "local", Provider: "openai", Model: "llama",
			BaseURL: "http://llm.example.com/v1", APIKeySealed: []byte("ignored"), NoKey: true}, t0)
		if err != nil {
			t.Fatal(err)
		}
		if !m.NoKey || m.APIKeySealed != nil {
			t.Fatalf("created = %+v; want no key and the no-key mark", m)
		}
		// The default with no key goes to llm_settings with none.
		if r, found := settings(t, s); !found || r.APIKeySealed != nil {
			t.Errorf("llm_settings = %+v, %v; want the default with no key", r, found)
		}

		if found, err := s.UpdateLLMModel(ctx, m.ID, "http://llm.example.com/v1", []byte("k1"), t0.Add(time.Hour)); err != nil || !found {
			t.Fatalf("UpdateLLMModel with a key = %v, %v", found, err)
		}
		if got := modelByID(t, s, m.ID); got.NoKey || !bytes.Equal(got.APIKeySealed, []byte("k1")) {
			t.Errorf("after a key = %+v; want the key and no no-key mark", got)
		}
		// No key in the update keeps both as they are.
		if found, err := s.UpdateLLMModel(ctx, m.ID, "http://llm.example.com/v1", nil, t0.Add(2*time.Hour)); err != nil || !found {
			t.Fatal(found, err)
		}
		if got := modelByID(t, s, m.ID); got.NoKey || !bytes.Equal(got.APIKeySealed, []byte("k1")) {
			t.Errorf("after an update with no key = %+v; want the key kept", got)
		}

		setMark(t, s, "global", m.ID, "auth")
		if found, err := s.UpdateLLMModelNoKey(ctx, m.ID, "http://other.example.com/v1", t0.Add(3*time.Hour)); err != nil || !found {
			t.Fatalf("UpdateLLMModelNoKey = %v, %v", found, err)
		}
		got := modelByID(t, s, m.ID)
		if !got.NoKey || got.APIKeySealed != nil || got.BaseURL != "http://other.example.com/v1" {
			t.Errorf("after the no-key update = %+v", got)
		}
		if _, marked := markOf(t, s, "global", m.ID); marked {
			t.Error("the no-key update left the auth mark")
		}
		if r, _ := settings(t, s); r.APIKeySealed != nil || r.BaseURL != "http://other.example.com/v1" {
			t.Errorf("llm_settings = %+v; want the default with no key", r)
		}
		if found, err := s.UpdateLLMModelNoKey(ctx, "no-such-id", "http://x.example.com", t0); err != nil || found {
			t.Errorf("UpdateLLMModelNoKey of a missing entry = %v, %v", found, err)
		}
	})

	t.Run("team", func(t *testing.T) {
		m, err := s.CreateTeamModel(ctx, TeamModel{TeamID: team, Name: "local", Provider: "openai", Model: "llama",
			BaseURL: "http://llm.example.com/v1", APIKeySealed: []byte("ignored"), NoKey: true}, t0)
		if err != nil {
			t.Fatal(err)
		}
		if !m.NoKey || m.APIKeySealed != nil {
			t.Fatalf("created = %+v; want no key and the no-key mark", m)
		}
		if found, err := s.UpdateTeamModel(ctx, team, m.ID, nil, nil, []byte("k1"), t0); err != nil || !found {
			t.Fatal(found, err)
		}
		if got, _ := teamModelByID(t, s, team, m.ID); got.NoKey || !bytes.Equal(got.APIKeySealed, []byte("k1")) {
			t.Errorf("after a key = %+v", got)
		}
		setMark(t, s, "team", m.ID, "auth")
		if found, err := s.UpdateTeamModelNoKey(ctx, team, m.ID, strp("renamed"), strp("http://other.example.com"), t0); err != nil || !found {
			t.Fatal(found, err)
		}
		got, _ := teamModelByID(t, s, team, m.ID)
		if !got.NoKey || got.APIKeySealed != nil || got.Name != "renamed" || got.BaseURL != "http://other.example.com" {
			t.Errorf("after the no-key update = %+v", got)
		}
		if _, marked := markOf(t, s, "team", m.ID); marked {
			t.Error("the no-key update left the auth mark")
		}
	})
}
