package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/gopaytech/pergent.sh/internal/endpoint"
)

// DefaultSubstrateAddress is the Substrate API address used when the setting
// is empty: the in-cluster service of a standard install.
const DefaultSubstrateAddress = "api.ate-system.svc:443"

// SubstrateSettings is the Substrate card of Global settings. Enabled is the
// switch. WorkerLabels pick the workers a run may use and may be empty.
type SubstrateSettings struct {
	Enabled      bool
	Address      string
	Atespace     string
	CallbackURL  string
	WorkerLabels map[string]string

	// callbackFromConfig is true when WithDefaults filled the callback URL
	// from the config, so Check can say where to fix it.
	callbackFromConfig bool
}

// WithDefaults trims the atespace, the address and the callback URL, then
// fills an empty address and an empty callback URL. A value that is set stays
// as it is, apart from the trim.
func (s SubstrateSettings) WithDefaults(callbackURL string) SubstrateSettings {
	s.Atespace = strings.TrimSpace(s.Atespace)
	s.Address = strings.TrimSpace(s.Address)
	s.CallbackURL = strings.TrimSpace(s.CallbackURL)
	if s.Address == "" {
		s.Address = DefaultSubstrateAddress
	}
	if s.CallbackURL == "" {
		s.CallbackURL = strings.TrimSpace(callbackURL)
		s.callbackFromConfig = s.CallbackURL != ""
	}
	return s
}

// validPort is true for a port written as digits, from 1 to 65535.
func validPort(p string) bool {
	if p == "" || len(p) > 5 {
		return false
	}
	for _, r := range p {
		if r < '0' || r > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(p)
	return err == nil && n >= 1 && n <= 65535
}

// MaxWorkerLabels is the most worker labels a run may name.
const MaxWorkerLabels = 10

// Check returns one reason for each field that is empty or does not parse,
// and nothing when the fields are good. It checks the fields only: the
// image, the token file and the cluster are checked elsewhere. A reason never
// repeats the value of the field, so no user info can leak. The settings, the
// problems of the page and a launch all use it.
func (s SubstrateSettings) Check() []string {
	var reasons []string
	if strings.TrimSpace(s.Atespace) == "" {
		reasons = append(reasons, "The atespace is empty. Set the atespace that pergent.sh runs in.")
	}
	if s.Address == "" {
		reasons = append(reasons, "The Substrate address is empty. Set it as host:port.")
	}
	if s.CallbackURL == "" {
		reasons = append(reasons, "The callback URL is empty. Set the URL that runs use to reach pergent.sh.")
	}
	return append(reasons, s.checkValues()...)
}

// CheckValues is Check for the values that are set only: an empty field is
// not a reason. It is what a save with the switch off must pass.
func (s SubstrateSettings) CheckValues() []string { return s.checkValues() }

// callbackReason is the reason for a callback URL that a launch would refuse.
const callbackReason = "The callback URL must be an http or https URL with a DNS name as host (not an IP address), a port from 1 to 65535, and no user info, query or fragment."

func (s SubstrateSettings) checkValues() []string {
	var reasons []string
	if a := strings.TrimSpace(s.Atespace); a != "" && len(validation.IsDNS1123Label(a)) != 0 {
		reasons = append(reasons, "The atespace must be a DNS label: lower case letters, digits and -, at most 63 characters, starting and ending with a letter or digit.")
	}
	if s.Address != "" {
		host, port, err := net.SplitHostPort(s.Address)
		if err != nil || !validHost(host) || !validPort(port) || strings.IndexFunc(s.Address, unicode.IsSpace) >= 0 {
			reasons = append(reasons, "The Substrate address must be host:port, with a DNS name or an IP address as host, no scheme, no path, no spaces, and a port from 1 to 65535.")
		}
	}
	if s.CallbackURL != "" {
		if _, err := endpoint.ParseCallback(s.CallbackURL); err != nil {
			if s.callbackFromConfig {
				reasons = append(reasons, "The callback URL from the config file (callback_url, or public_url when it is not set) can't be used by Substrate runs. Set the callback URL on the Substrate card in Global settings. "+callbackReason)
			} else {
				reasons = append(reasons, callbackReason)
			}
		}
	}
	if len(s.WorkerLabels) > MaxWorkerLabels {
		reasons = append(reasons, fmt.Sprintf("There are at most %d worker labels.", MaxWorkerLabels))
	}
	bad := false
	for k, v := range s.WorkerLabels {
		if len(validation.IsQualifiedName(k)) != 0 || len(validation.IsValidLabelValue(v)) != 0 {
			bad = true
			break
		}
	}
	if bad {
		reasons = append(reasons, "A worker label needs a Kubernetes label key and a label value: letters, digits, -, _ and ., starting and ending with a letter or digit, at most 63 characters (the key may have a DNS prefix and /).")
	}
	return reasons
}

// validHost is true for a DNS name or an IP address, in any case.
func validHost(h string) bool {
	return net.ParseIP(h) != nil || endpoint.IsDNSName(h)
}

// substrateSettingsLock serialises SaveSubstrateSettings, so each save reads
// the values the save before it wrote.
const substrateSettingsLock = 0x7375_6273 // "subs"

const substrateColumns = `substrate_enabled, substrate_address, substrate_atespace, substrate_callback_url, substrate_worker_labels`

// scanSubstrate reads the 5 columns of substrateColumns. NULL is the zero
// value; NULL and an empty object are no worker labels.
func scanSubstrate(row pgx.Row) (SubstrateSettings, error) {
	var (
		enabled                     *bool
		address, atespace, callback *string
		labels                      []byte
		out                         SubstrateSettings
	)
	if err := row.Scan(&enabled, &address, &atespace, &callback, &labels); err != nil {
		return SubstrateSettings{}, err
	}
	if enabled != nil {
		out.Enabled = *enabled
	}
	if address != nil {
		out.Address = *address
	}
	if atespace != nil {
		out.Atespace = *atespace
	}
	if callback != nil {
		out.CallbackURL = *callback
	}
	if len(labels) > 0 {
		var m map[string]string
		if err := json.Unmarshal(labels, &m); err != nil {
			return SubstrateSettings{}, fmt.Errorf("store: substrate worker labels: %w", err)
		}
		if len(m) > 0 {
			out.WorkerLabels = m
		}
	}
	return out, nil
}

// SubstrateSettings returns the Substrate card. It is the zero value (switch
// off, every field empty) when nothing was saved. No default is filled in:
// that is WithDefaults.
func (s *Store) SubstrateSettings(ctx context.Context) (SubstrateSettings, error) {
	v, err := scanSubstrate(s.pool.QueryRow(ctx, `SELECT `+substrateColumns+` FROM repo_defaults WHERE id = 1`))
	if errors.Is(err, pgx.ErrNoRows) {
		return SubstrateSettings{}, nil
	}
	return v, err
}

// SaveSubstrateSettings stores v and returns the values it replaced. It is
// one transaction, and it writes its own 5 columns only, as the security
// switch does: the other defaults, and the other writers of repo_defaults,
// are left as they are. An empty text and no worker labels are stored as
// NULL; the switch is stored as given. now is the update time of a row that
// is created; an existing row keeps its own.
func (s *Store) SaveSubstrateSettings(ctx context.Context, v SubstrateSettings, now time.Time) (before SubstrateSettings, err error) {
	var labels any // NULL for none
	if len(v.WorkerLabels) > 0 {
		b, err := json.Marshal(v.WorkerLabels)
		if err != nil {
			return SubstrateSettings{}, fmt.Errorf("store: substrate worker labels: %w", err)
		}
		labels = b
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return SubstrateSettings{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(substrateSettingsLock)); err != nil {
		return SubstrateSettings{}, err
	}
	before, err = scanSubstrate(tx.QueryRow(ctx, `SELECT `+substrateColumns+` FROM repo_defaults WHERE id = 1`))
	if errors.Is(err, pgx.ErrNoRows) {
		before, err = SubstrateSettings{}, nil
	}
	if err != nil {
		return SubstrateSettings{}, err
	}
	// A conflict updates only the 5 columns, so the other defaults stay.
	if _, err := tx.Exec(ctx, `INSERT INTO repo_defaults (id, substrate_enabled, substrate_address, substrate_atespace,
			substrate_callback_url, substrate_worker_labels, updated_at)
		VALUES (1, $1, NULLIF($2::text, ''), NULLIF($3::text, ''), NULLIF($4::text, ''), $5::jsonb, $6)
		ON CONFLICT (id) DO UPDATE SET substrate_enabled = EXCLUDED.substrate_enabled,
			substrate_address = EXCLUDED.substrate_address, substrate_atespace = EXCLUDED.substrate_atespace,
			substrate_callback_url = EXCLUDED.substrate_callback_url, substrate_worker_labels = EXCLUDED.substrate_worker_labels`,
		v.Enabled, v.Address, v.Atespace, v.CallbackURL, labels, now); err != nil {
		return SubstrateSettings{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SubstrateSettings{}, err
	}
	return before, nil
}
