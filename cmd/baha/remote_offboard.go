package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/cli"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/onboardingbundle"
)

// remoteOffboardCommand implements the scoped remote offboarding introduced by
// 0429-031: removing one imported Dev Remote profile revokes exactly that
// profile's workstation device identity on its Core and removes only the local
// state the profile owns. Enrollment, renewal and every other profile — its
// connection profile, identity, Target definition and host trust — stay
// untouched.
//
// The command is deliberately strict in both directions:
//
//   - Fail-closed remote boundary. The live revoke uses the profile's own
//     device certificate against the profile's pinned Core, and the strict
//     receipt must confirm exactly this workstation identity. Any refusal or
//     contract mismatch aborts before a single local change.
//   - Fail-closed local boundary. Every owned path is re-validated against the
//     strict profile before removal (versioned contract, CA pin, private
//     identity root, exact installation/station binding), and nothing outside
//     those owned paths is ever removed. A shared CA another connection still
//     references is preserved by the existing cleanup owner.
//
// The command is repeat-safe: a completed offboard reports "nothing to
// offboard", and a partially completed one converges by re-running.
func remoteOffboardCommand() *cli.Command {
	return &cli.Command{
		Name:    "offboard",
		Summary: "Remove this workstation's remote Core profile and revoke its own device access",
		Usage:   "baha platform remote offboard [--target NAME] [--yes] [--confirm-device-revoked]",
		Long:    "Revokes exactly this profile's workstation device identity on its remote Core, then removes only the local state this profile owns: the owned workstation identity directory, the connection profile, the Target definition and the owned host-trust conveniences. Other workstation profiles on this machine keep their access and trust. Removing the profile never removes the Core installation, apps or data. Requires --yes, or an interactive confirmation on a terminal; --confirm-device-revoked skips the live revoke only when the Core already refuses this device identity (for example after the owner revoked it).",
		Run:     runRemoteOffboard,
	}
}

func parseRemoteOffboardArgs(args []string) (yes bool, confirmRevoked bool, err error) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--yes":
			yes = true
		case arg == "--confirm-device-revoked":
			confirmRevoked = true
		default:
			if strings.HasPrefix(arg, "-") {
				return false, false, unknownOptionUsage("baha platform remote offboard", arg, "--yes", "--confirm-device-revoked")
			}
			return false, false, usageError("baha platform remote offboard takes no positional arguments", "Run baha platform remote offboard --target NAME --yes.")
		}
	}
	return yes, confirmRevoked, nil
}

// remoteOffboardTargetName returns the explicitly selected Target name — the
// global --target override or the activated environment selection — without
// requiring the name to resolve: an explicit name that is no longer configured
// is exactly the converged state a repeat offboard reports.
func remoteOffboardTargetName(ctx context.Context) string {
	if name := strings.TrimSpace(targetOverrideFromContext(ctx)); name != "" {
		return name
	}
	return strings.TrimSpace(os.Getenv("BASEHARBOR_TARGET"))
}

func runRemoteOffboard(ctx context.Context, args []string, out, errOut io.Writer) error {
	yes, confirmRevoked, err := parseRemoteOffboardArgs(args)
	if err != nil {
		return err
	}
	target := remoteOffboardTargetName(ctx)
	if target == "" {
		resolved, err := effectiveTarget(ctx)
		if err != nil {
			return err
		}
		target = resolved.Name
	}
	cfg, err := deployment.LoadConfig()
	if err != nil {
		return err
	}
	_, configured := cfg.Targets[target]
	dataRoot, err := deployment.DataRoot()
	if err != nil {
		return err
	}
	profilePath := filepath.Join(dataRoot, "remote-connections", target, "profile.json")
	profileInfo, profileErr := os.Lstat(profilePath)
	if profileErr == nil && !profileInfo.Mode().IsRegular() {
		return fmt.Errorf("connection profile %s is not a regular file", profilePath)
	}
	if profileErr != nil && !errors.Is(profileErr, os.ErrNotExist) {
		return profileErr
	}

	// Repeat-safe terminal: a name that is not a configured Target and carries
	// no profile was never an imported remote profile (or is already fully
	// offboarded). Nothing owned exists; report success without changes.
	if !configured {
		if profileErr == nil {
			return fmt.Errorf("connection profile %s exists but Target %q is not configured; refusing to remove unattributable state", profilePath, target)
		}
		fmt.Fprintf(out, "Target %q is not a connected remote Core profile; nothing to offboard.\n", target)
		return nil
	}
	resolved, err := cfg.ResolveTarget(target, "")
	if err != nil {
		return err
	}
	if !remoteCoreTarget(resolved) {
		return usageError("remote offboard applies to a Target imported as a remote Core profile", "Local Targets have no remote workstation device profile; detach one with baha target remove NAME if that is what you want.")
	}
	if profileErr != nil {
		// Orphan state: a configured remote Target without its profile cannot
		// be attributed safely. Preserve everything instead of guessing.
		return fmt.Errorf("Target %q is configured as a remote Core Target but its connection profile %s is missing; refusing to guess which local state to remove. Restore the profile or detach the Target explicitly with baha target remove %s", target, profilePath, target)
	}

	profile, profileTenant, err := readRemoteOffboardProfile(profilePath, target)
	if err != nil {
		return err
	}

	// The owned workstation identity. Its absence after a completed profile
	// exists is a known partial state (an earlier offboard revoked the device
	// before removing the identity); it then skips the live revoke instead of
	// failing, because the device key material is gone with it.
	identity, err := loadRemoteOffboardIdentity(dataRoot, profile, profileTenant)
	if err != nil {
		if errors.Is(err, errRemoteOffboardIdentityAbsent) {
			identity = nil
		} else {
			return err
		}
	}

	if !yes {
		if noInput(ctx) || !readerIsTerminal(onboardingInput) {
			return usageError("remote offboard requires --yes without a terminal confirmation", "Run baha platform remote offboard --target NAME --yes.")
		}
		fmt.Fprintln(out, "This revokes this workstation's device access on the remote Core and removes only this profile's owned local state.")
		fmt.Fprintln(out, "Other workstation profiles on this machine keep their access and trust.")
		ok, err := promptYesNo(bufio.NewReader(onboardingInput), out, "Revoke device access and remove profile "+target+"?", false)
		if err != nil {
			return err
		}
		if !ok {
			fmt.Fprintln(out, "Cancelled. No changes were made.")
			return nil
		}
	}

	// Remote boundary first: the live device revoke is the only consequential
	// remote effect, and it happens before any local removal.
	switch {
	case confirmRevoked:
		fmt.Fprintln(out, "[INFO] Skipped the live device revoke: --confirm-device-revoked attests the Core already refuses this workstation identity.")
	case identity == nil:
		fmt.Fprintln(out, "[INFO] The owned workstation identity is already absent; skipped the live device revoke (an earlier offboard or a manual removal).")
	default:
		if err := revokeRemoteWorkstationDevice(ctx, profile, profileTenant, identity); err != nil {
			return err
		}
		fmt.Fprintf(out, "[OK] Revoked this workstation's device access on Core %s.\n", profile.Core.URL)
	}

	if err := removeRemoteOffboardLocalState(ctx, target, dataRoot, identity, out); err != nil {
		return err
	}
	fmt.Fprintf(out, "[OK] Removed owned workstation state for Target %q. Other profiles are untouched.\n", target)
	return nil
}

// errRemoteOffboardIdentityAbsent marks the owned identity directory as gone.
// It is a distinct, non-fatal state: the device key material left with it, so
// the live revoke is skipped instead of attempted without a key.
var errRemoteOffboardIdentityAbsent = errors.New("owned workstation identity is absent")

// remoteOffboardIdentity is the re-validated owned device identity of exactly
// one connection profile.
type remoteOffboardIdentity struct {
	dir          string
	installation string
	station      string
}

// loadRemoteOffboardIdentity re-validates the strict profile's owned identity
// directory before anything is removed: the directory must live inside the
// private identity root, be a real (non-symlink) directory named exactly after
// the installation and station, and its strict identity metadata must bind to
// exactly the profile Target's tenant. Corrupt or foreign state fails closed.
func loadRemoteOffboardIdentity(dataRoot string, profile *remoteConnectionProfile, profileTenant string) (*remoteOffboardIdentity, error) {
	if profile.Device == nil || strings.TrimSpace(profile.Device.IdentityDir) == "" {
		return nil, fmt.Errorf("connection profile carries no workstation device identity; refusing to remove state that cannot be attributed to a device")
	}
	identityRoot := filepath.Join(dataRoot, "remote-workstations")
	rootInfo, err := os.Lstat(identityRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: the identity root %s does not exist", errRemoteOffboardIdentityAbsent, identityRoot)
		}
		return nil, fmt.Errorf("owned identity root %s: %w", identityRoot, err)
	}
	if !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("owned identity root is not a real directory: %s", identityRoot)
	}
	dir := filepath.Clean(profile.Device.IdentityDir)
	if !strings.HasPrefix(dir, identityRoot+string(os.PathSeparator)) {
		return nil, fmt.Errorf("workstation identity directory is outside the owned identity root: %s", dir)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", errRemoteOffboardIdentityAbsent, dir)
		}
		return nil, fmt.Errorf("owned workstation identity %s: %w", dir, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("workstation identity path is not a real directory: %s", dir)
	}
	meta, err := readRemoteOffboardIdentityMeta(filepath.Join(dir, "identity.json"))
	if err != nil {
		return nil, err
	}
	if meta.ContractVersion != onboardingbundle.Contract {
		return nil, fmt.Errorf("workstation identity contract %q is not owned by this client", meta.ContractVersion)
	}
	if meta.InstallationID != profileTenant || meta.Station == "" {
		return nil, fmt.Errorf("workstation identity %q/%q does not bind to this profile Target's installation %q", meta.InstallationID, meta.Station, profileTenant)
	}
	if filepath.Base(dir) != meta.InstallationID+"-"+meta.Station {
		return nil, fmt.Errorf("workstation identity directory %s does not match its installation and station", dir)
	}
	for _, name := range []string{"certificate.pem", "private-key.pem"} {
		fileInfo, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !fileInfo.Mode().IsRegular() {
			return nil, fmt.Errorf("owned workstation identity is missing its %s", name)
		}
	}
	return &remoteOffboardIdentity{dir: dir, installation: meta.InstallationID, station: meta.Station}, nil
}

type remoteOffboardIdentityMeta struct {
	ContractVersion string    `json:"contract_version"`
	CoreURL         string    `json:"core_url"`
	InstallationID  string    `json:"installation_id"`
	Station         string    `json:"station"`
	Serial          string    `json:"serial"`
	ExpiresAt       time.Time `json:"expires_at"`
}

func readRemoteOffboardIdentityMeta(path string) (*remoteOffboardIdentityMeta, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("workstation identity metadata: %w", err)
	}
	defer file.Close()
	var meta remoteOffboardIdentityMeta
	decoder := json.NewDecoder(io.LimitReader(file, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&meta); err != nil {
		return nil, fmt.Errorf("workstation identity metadata is not the strict owned contract: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("workstation identity metadata has trailing data")
	}
	return &meta, nil
}

// readRemoteOffboardProfile loads exactly one owned connection profile with
// the same strict validation the connection dialer applies (versioned contract,
// exact Target binding, HTTPS origin, pinned CA), so an unknown or foreign
// profile is never used to justify a removal. Expiry is deliberately not a
// blocker: an expired profile must still be offboardable.
func readRemoteOffboardProfile(path, target string) (*remoteConnectionProfile, string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer file.Close()
	var profile remoteConnectionProfile
	decoder := json.NewDecoder(io.LimitReader(file, 128<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&profile); err != nil {
		return nil, "", fmt.Errorf("connection profile is not the strict owned contract: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, "", errors.New("connection profile has trailing data")
	}
	if profile.Version != remoteConnectionProfileVersion {
		return nil, "", fmt.Errorf("connection profile version %q is not owned by this client", profile.Version)
	}
	if strings.TrimSpace(profile.Name) == "" {
		return nil, "", errors.New("connection profile has no remote Core name")
	}
	coreOrigin, err := verifiedRemoteOffboardCoreOrigin(profile.Core.URL)
	if err != nil {
		return nil, "", err
	}
	if strings.TrimSpace(profile.Core.InstallationID) == "" {
		return nil, "", errors.New("connection profile has no Core installation identity")
	}
	pinned := make([]byte, hex.DecodedLen(len(profile.Trust.SHA256)))
	if _, err := hex.Decode(pinned, []byte(profile.Trust.SHA256)); err != nil || len(pinned) != sha256.Size {
		return nil, "", errors.New("connection profile CA pin is invalid")
	}
	sum := sha256.Sum256([]byte(profile.Trust.CAPEM))
	if !bytes.Equal(sum[:], pinned) {
		return nil, "", errors.New("connection profile CA pin does not match its CA")
	}
	profileTenant := ""
	for _, entry := range profile.Targets {
		if entry.Name == target {
			if profileTenant != "" {
				return nil, "", fmt.Errorf("connection profile declares Target %q twice", target)
			}
			profileTenant = strings.TrimSpace(entry.TenantID)
		}
	}
	if profileTenant == "" {
		return nil, "", fmt.Errorf("connection profile does not declare Target %q", target)
	}
	if coreOrigin != strings.TrimRight(profile.Core.URL, "/") {
		return nil, "", errors.New("connection profile Core origin changed after verification")
	}
	return &profile, profileTenant, nil
}

// verifiedRemoteOffboardCoreOrigin applies the same origin discipline as the
// remote connection dialer to the profile's Core URL: an HTTPS origin without
// credentials, a path or a query (loopback may use plain HTTP for local test
// installs). It returns the trimmed origin the revoke request must use.
func verifiedRemoteOffboardCoreOrigin(coreURL string) (string, error) {
	parsed, err := neturl.Parse(coreURL)
	if err != nil || parsed.Host == "" {
		return "", errors.New("remote Core URL must be an HTTPS origin")
	}
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && parsed.Hostname() == "127.0.0.1") {
		return "", errors.New("remote Core URL must be an HTTPS origin")
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", errors.New("remote Core URL must not contain a path")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("remote Core URL must not contain credentials, query or fragment")
	}
	return strings.TrimRight(coreURL, "/"), nil
}

// revokeRemoteWorkstationDevice performs the one remote effect of offboarding:
// a device self-revoke for exactly this profile's identity. It authenticates
// with the profile's own device certificate against the profile's pinned Core
// (the same mTLS boundary the Core's device middleware enforces), posts the
// strict station field and requires the strict receipt to confirm exactly this
// installation and station. Every refusal or mismatch aborts with the local
// state preserved.
func revokeRemoteWorkstationDevice(ctx context.Context, profile *remoteConnectionProfile, profileTenant string, identity *remoteOffboardIdentity) error {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(profile.Trust.CAPEM)) {
		return errors.New("remote Core CA cannot be verified")
	}
	pair, err := tls.LoadX509KeyPair(
		filepath.Join(identity.dir, "certificate.pem"),
		filepath.Join(identity.dir, "private-key.pem"),
	)
	if err != nil {
		return errors.New("workstation device key material could not be loaded; local state is preserved")
	}
	client := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion:   tls.VersionTLS13,
				RootCAs:      roots,
				Certificates: []tls.Certificate{pair},
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	body, err := json.Marshal(struct {
		Station string `json:"station"`
	}{Station: identity.station})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(profile.Core.URL, "/")+"/api/v1/workstations/revoke", bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("revoke the workstation device identity on the Core: %w; local state is preserved", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(response.Body, 256))
		detail := strings.TrimSpace(string(snippet))
		if detail != "" {
			detail = ": " + detail
		}
		switch response.StatusCode {
		case http.StatusUnauthorized:
			return fmt.Errorf("the Core no longer accepts this workstation device identity (already revoked, expired or unknown)%s; local state is preserved. Ask the Core owner to confirm, or re-run with --confirm-device-revoked when the access is already gone", detail)
		case http.StatusForbidden:
			return fmt.Errorf("the Core refused the device self-revoke binding%s; local state is preserved", detail)
		case http.StatusNotFound:
			return fmt.Errorf("the Core does not expose the device self-revoke endpoint%s; local state is preserved", detail)
		default:
			return fmt.Errorf("the Core refused the device self-revoke (HTTP %d)%s; local state is preserved", response.StatusCode, detail)
		}
	}
	var receipt struct {
		InstallationID string    `json:"installation_id"`
		Station        string    `json:"station"`
		Revoked        bool      `json:"revoked"`
		At             time.Time `json:"at"`
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&receipt); err != nil {
		return errors.New("the Core revoke receipt is not the strict contract; local state is preserved")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("the Core revoke receipt has trailing data; local state is preserved")
	}
	if receipt.InstallationID != profileTenant || receipt.Station != identity.station || !receipt.Revoked || receipt.At.IsZero() {
		return errors.New("the Core revoke receipt does not confirm exactly this workstation identity; local state is preserved")
	}
	return nil
}

// removeRemoteOffboardLocalState removes exactly the local state one profile
// owns, in an order that keeps every step idempotent so a failed run converges
// by re-running: host-trust conveniences (a CA another connection still
// references is preserved by the existing owner), the onboarding connection
// cache, the owned identity directory, the connection profile, the Target
// definition and a stale persisted selection.
func removeRemoteOffboardLocalState(ctx context.Context, target, dataRoot string, identity *remoteOffboardIdentity, out io.Writer) error {
	if err := cleanupWorkstationConveniences(ctx, target, out); err != nil {
		return fmt.Errorf("remove owned host-trust conveniences: %w; rerun the offboard to converge", err)
	}
	if err := removeOnboardingConnection(target); err != nil {
		return fmt.Errorf("remove the owned onboarding connection cache: %w; rerun the offboard to converge", err)
	}
	if identity != nil {
		if err := removeOwnedIdentityDirectory(identity.dir); err != nil {
			return fmt.Errorf("remove the owned workstation identity: %w; rerun the offboard to converge", err)
		}
	}
	if err := removeOwnedConnectionProfile(dataRoot, target); err != nil {
		return fmt.Errorf("remove the owned connection profile: %w; rerun the offboard to converge", err)
	}
	if err := detachRemoteOffboardTarget(target); err != nil {
		return fmt.Errorf("detach the Target definition: %w; rerun the offboard to converge", err)
	}
	if active, err := readPersistedTarget(); err == nil && active == target {
		if err := clearPersistedTarget(); err != nil {
			return fmt.Errorf("clear the stale persisted Target selection: %w; rerun the offboard to converge", err)
		}
	}
	return nil
}

func removeOwnedIdentityDirectory(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("workstation identity path is not a real directory: %s", dir)
	}
	return os.RemoveAll(dir)
}

func removeOwnedConnectionProfile(dataRoot, target string) error {
	profileDir := filepath.Join(dataRoot, "remote-connections", target)
	profilePath := filepath.Join(profileDir, "profile.json")
	info, err := os.Lstat(profilePath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// Already removed by an earlier converged step.
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		return fmt.Errorf("connection profile is not a regular file: %s", profilePath)
	default:
		if err := os.Remove(profilePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	// Remove the profile directory only when this offboard left it empty; a
	// directory holding anything else is never touched.
	if entries, readErr := os.ReadDir(profileDir); readErr == nil && len(entries) == 0 {
		_ = os.Remove(profileDir)
	}
	return nil
}

// detachRemoteOffboardTarget removes exactly one remote Target definition with
// the same exact-write concurrency guard the Target owner uses, clearing a
// stale default selection in the same save. An already-detached Target is a
// no-op.
func detachRemoteOffboardTarget(target string) error {
	unlock, err := lockExistingTargetDefinitionLifecycle(target)
	if err != nil {
		return err
	}
	defer unlock()
	cfg, expected, err := deployment.LoadConfigForMutation()
	if err != nil {
		return err
	}
	_, exists := cfg.Targets[target]
	if !exists && cfg.DefaultTarget != target {
		return nil
	}
	delete(cfg.Targets, target)
	if cfg.DefaultTarget == target {
		cfg.DefaultTarget = ""
	}
	return cfg.SaveExpected(expected)
}
