// Package secretsync checks stacks' Vault secret mappings in the background and records whether
// the secrets changed since the stack was deployed. It delivers nothing to workloads: it only
// reads Vault metadata (or, without versions, values it never keeps) and stores states.
package secretsync

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	sourceDS "github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/gitops/secrets"
	"github.com/portainer/portainer/api/stacks/deployments"

	"github.com/rs/zerolog/log"
)

const (
	// firstRetryDelay is the wait after the first transient failure; it doubles up to the interval
	firstRetryDelay = 15 * time.Second
	// minWake keeps the loop from spinning when many stacks are due at once
	minWake = time.Second
	// syncNowCooldown bounds how often a manual sync may read Vault for one stack
	syncNowCooldown = 10 * time.Second
	// maxErrorLength keeps stored errors short
	maxErrorLength = 300
)

// pathKey names one Vault source and path of one stack
type pathKey struct {
	stackID  portainer.StackID
	sourceID portainer.SourceID
	path     string
}

// observation is what one check of a path found
type observation struct {
	state       portainer.StackSecretSyncState
	versions    map[string]int
	fingerprint string
	err         string
}

// Reconciler checks the secret mappings of every stack on an interval
type Reconciler struct {
	store    dataservices.DataStore
	interval time.Duration
	now      func() time.Time

	readVersions func(ctx context.Context, config *portainer.VaultConfig, path string) (map[string]int, error)
	readValues   func(ctx context.Context, config *portainer.VaultConfig, path string) (map[string]string, error)

	wake     chan struct{}
	deployed chan struct{}

	// checkMu serializes checks, so the loop and a manual sync never check at the same time
	checkMu sync.Mutex
	// flushMu serializes writing recorded deployments, so they are stored in order
	flushMu sync.Mutex

	mu sync.Mutex
	// fingerprints are the deployed fingerprints of paths without versions (KV v1). They live
	// only in memory: after a restart, the first check becomes the baseline.
	fingerprints map[pathKey]string
	// changedSources are sources whose stacks are checked at the next pass
	changedSources map[portainer.SourceID]struct{}
	// pendingDeploys are recorded deployments not stored yet; the newest per stack wins
	pendingDeploys map[portainer.StackID]pendingDeploy
	// deploySeq counts recorded deployments; deployedSeq is the count when each path was last
	// deployed, so a check that started earlier never overwrites what a deployment recorded
	deploySeq   uint64
	deployedSeq map[pathKey]uint64
}

type pendingDeploy struct {
	versions []portainer.StackSecretVersions
	at       int64
}

// NewReconciler creates a reconciler that checks each stack every interval
func NewReconciler(store dataservices.DataStore, interval time.Duration) *Reconciler {
	return &Reconciler{
		store:          store,
		interval:       interval,
		now:            time.Now,
		readVersions:   secrets.ReadVaultSecretVersions,
		readValues:     secrets.ResolveVaultSecretValues,
		wake:           make(chan struct{}, 1),
		deployed:       make(chan struct{}, 1),
		fingerprints:   make(map[pathKey]string),
		changedSources: make(map[portainer.SourceID]struct{}),
		pendingDeploys: make(map[portainer.StackID]pendingDeploy),
		deployedSeq:    make(map[pathKey]uint64),
	}
}

// Start runs the loop until ctx ends
func (r *Reconciler) Start(ctx context.Context) {
	if r == nil || r.store == nil {
		return
	}

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-r.deployed:
				r.flushDeploys()
			}
		}
	}()

	go func() {
		for ctx.Err() == nil {
			delay := r.runOnce(ctx)
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-r.wake:
				timer.Stop()
			case <-timer.C:
			}
		}
	}()
}

// NotifySourceChanged checks the stacks that use the source at the next pass, which starts now.
// Call it after a committed source change.
func (r *Reconciler) NotifySourceChanged(sourceID portainer.SourceID) {
	r.mu.Lock()
	r.changedSources[sourceID] = struct{}{}
	r.mu.Unlock()

	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// RecordDeployed takes the Vault versions a successful deployment of the stack ran with as the
// baseline its checks compare against. It is called from deployments, so it only queues them:
// it never waits for a check or writes to the database, which a caller may hold a transaction on.
func (r *Reconciler) RecordDeployed(stackID portainer.StackID, versions []portainer.StackSecretVersions) {
	r.mu.Lock()
	r.deploySeq++
	for _, v := range versions {
		key := pathKey{stackID: stackID, sourceID: v.SourceID, path: v.Path}
		r.deployedSeq[key] = r.deploySeq
		if v.Fingerprint != "" {
			r.fingerprints[key] = v.Fingerprint
		} else {
			delete(r.fingerprints, key)
		}
	}
	r.pendingDeploys[stackID] = pendingDeploy{versions: versions, at: r.now().Unix()}
	r.mu.Unlock()

	select {
	case r.deployed <- struct{}{}:
	default:
	}
}

// flushDeploys stores the queued deployments
func (r *Reconciler) flushDeploys() {
	r.flushMu.Lock()
	defer r.flushMu.Unlock()

	r.mu.Lock()
	pending := r.pendingDeploys
	r.pendingDeploys = make(map[portainer.StackID]pendingDeploy)
	r.mu.Unlock()

	for stackID, deploy := range pending {
		if err := r.store.UpdateTx(func(tx dataservices.DataStoreTx) error {
			exists, err := tx.Stack().Exists(stackID)
			if err != nil || !exists {
				return err
			}

			record, err := readRecord(tx, stackID)
			if err != nil {
				return err
			}

			for _, v := range deploy.versions {
				entry := findPath(record, v.SourceID, v.Path)
				if entry == nil {
					record.Paths = append(record.Paths, portainer.StackSecretSyncPath{SourceID: v.SourceID, Path: v.Path})
					entry = &record.Paths[len(record.Paths)-1]
				}

				entry.State = portainer.StackSecretSyncSynced
				entry.Baseline = portainer.StackSecretSyncBaselineDeploy
				entry.DeployedVersions = maps.Clone(v.Versions)
				entry.ObservedVersions = maps.Clone(v.Versions)
				entry.LastSyncedAt = deploy.at
				entry.Error = ""
			}

			return tx.StackSecretSync().Update(stackID, record)
		}); err != nil {
			log.Warn().Err(err).Int("stack_id", int(stackID)).Msg("unable to record the Vault versions of a deployment")
		}
	}
}

// Status returns the stored sync status of the stack, limited to its current mappings, with a
// pending entry for each mapping not checked yet
func (r *Reconciler) Status(tx dataservices.DataStoreTx, stack *portainer.Stack) (*portainer.StackSecretSync, error) {
	record, err := readRecord(tx, stack.ID)
	if err != nil {
		return nil, err
	}

	status := *record
	status.Paths = make([]portainer.StackSecretSyncPath, 0, len(stack.SecretMappings))
	for _, key := range mappingPaths(stack) {
		if entry := findPath(record, key.sourceID, key.path); entry != nil {
			status.Paths = append(status.Paths, *entry)
			continue
		}

		status.Paths = append(status.Paths, portainer.StackSecretSyncPath{SourceID: key.sourceID, Path: key.path, State: portainer.StackSecretSyncPending})
	}

	return &status, nil
}

// SyncNow checks the stack at once, unless it was checked in the last few seconds, and returns
// its status
func (r *Reconciler) SyncNow(ctx context.Context, stackID portainer.StackID) (*portainer.StackSecretSync, error) {
	var stack *portainer.Stack
	var record *portainer.StackSecretSync
	if err := r.store.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		if stack, err = tx.Stack().Read(stackID); err != nil {
			return err
		}
		record, err = readRecord(tx, stackID)

		return err
	}); err != nil {
		return nil, err
	}

	if len(stack.SecretMappings) > 0 && r.now().Sub(time.Unix(record.LastCheckedAt, 0)) >= syncNowCooldown {
		if err := r.checkStack(ctx, stack); err != nil {
			return nil, err
		}
	}

	var status *portainer.StackSecretSync
	err := r.store.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		status, err = r.Status(tx, stack)

		return err
	})

	return status, err
}

// runOnce checks every due stack and returns how long to wait for the next one
func (r *Reconciler) runOnce(ctx context.Context) time.Duration {
	var stacks []portainer.Stack
	var records []portainer.StackSecretSync
	if err := r.store.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		if stacks, err = tx.Stack().ReadAll(func(s portainer.Stack) bool { return len(s.SecretMappings) > 0 }); err != nil {
			return err
		}
		records, err = tx.StackSecretSync().ReadAll()

		return err
	}); err != nil {
		log.Warn().Err(err).Msg("unable to read stacks for the Vault secret sync")
		return firstRetryDelay
	}

	r.removeOrphans(stacks, records)

	byStack := make(map[portainer.StackID]*portainer.StackSecretSync, len(records))
	for i := range records {
		byStack[records[i].StackID] = &records[i]
	}

	r.mu.Lock()
	changedSources := r.changedSources
	r.changedSources = make(map[portainer.SourceID]struct{})
	r.mu.Unlock()

	next := r.interval
	now := r.now()
	for i := range stacks {
		if ctx.Err() != nil {
			return minWake
		}

		stack := &stacks[i]
		record := byStack[stack.ID]
		if record != nil && !r.due(stack, record, now, changedSources) {
			next = min(next, time.Unix(record.NextCheckAt, 0).Sub(now))
			continue
		}

		if err := r.checkStack(ctx, stack); err != nil {
			log.Warn().Err(err).Int("stack_id", int(stack.ID)).Msg("unable to check the Vault secrets of a stack")
			next = min(next, firstRetryDelay)
			continue
		}

		next = min(next, r.nextDelay(stack.ID))
	}

	return max(next, minWake)
}

// due tells whether a stack with a record needs a check now
func (r *Reconciler) due(stack *portainer.Stack, record *portainer.StackSecretSync, now time.Time, changedSources map[portainer.SourceID]struct{}) bool {
	if record.NextCheckAt <= now.Unix() {
		return true
	}

	keys := mappingPaths(stack)
	for _, key := range keys {
		if _, ok := changedSources[key.sourceID]; ok {
			return true
		}
		if findPath(record, key.sourceID, key.path) == nil {
			// A mapping added since the last check
			return true
		}
	}

	return len(record.Paths) != len(keys)
}

func (r *Reconciler) nextDelay(stackID portainer.StackID) time.Duration {
	var record *portainer.StackSecretSync
	if err := r.store.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		record, err = readRecord(tx, stackID)

		return err
	}); err != nil {
		return firstRetryDelay
	}

	return time.Unix(record.NextCheckAt, 0).Sub(r.now())
}

// removeOrphans deletes the records of stacks that are gone or have no mappings left
func (r *Reconciler) removeOrphans(stacks []portainer.Stack, records []portainer.StackSecretSync) {
	withMappings := make(map[portainer.StackID]struct{}, len(stacks))
	for i := range stacks {
		withMappings[stacks[i].ID] = struct{}{}
	}

	for _, record := range records {
		if _, ok := withMappings[record.StackID]; ok {
			continue
		}

		if err := r.store.UpdateTx(func(tx dataservices.DataStoreTx) error {
			return tx.StackSecretSync().Delete(record.StackID)
		}); err != nil {
			log.Warn().Err(err).Int("stack_id", int(record.StackID)).Msg("unable to remove the Vault secret sync status of a stack")
			continue
		}

		r.mu.Lock()
		for key := range r.fingerprints {
			if key.stackID == record.StackID {
				delete(r.fingerprints, key)
			}
		}
		for key := range r.deployedSeq {
			if key.stackID == record.StackID {
				delete(r.deployedSeq, key)
			}
		}
		r.mu.Unlock()
	}
}

// checkStack checks every Vault path of the stack's mappings and stores the result
func (r *Reconciler) checkStack(ctx context.Context, stack *portainer.Stack) error {
	r.checkMu.Lock()
	defer r.checkMu.Unlock()

	// Store queued deployments first, and remember how many there were: a deployment recorded
	// while Vault is read is newer than what this check sees
	r.flushDeploys()
	r.mu.Lock()
	startSeq := r.deploySeq
	r.mu.Unlock()

	keys := mappingPaths(stack)
	observations := make(map[pathKey]observation, len(keys))

	sources, denied, err := r.readableSources(stack)
	if err != nil {
		return err
	}

	for _, key := range keys {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		src, ok := sources[key.sourceID]
		if !ok {
			observations[key] = observation{state: portainer.StackSecretSyncDenied, err: denied}
			continue
		}

		observations[key] = r.observe(ctx, src, key.path)
	}

	return r.store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		exists, err := tx.Stack().Exists(stack.ID)
		if err != nil || !exists {
			return err
		}

		record, err := readRecord(tx, stack.ID)
		if err != nil {
			return err
		}

		r.apply(record, keys, observations, startSeq)

		return tx.StackSecretSync().Update(stack.ID, record)
	})
}

// readableSources returns the Vault sources of the stack that the user who last changed it may
// still read, as the save-time check does, and why the others are refused
func (r *Reconciler) readableSources(stack *portainer.Stack) (map[portainer.SourceID]*portainer.Source, string, error) {
	username := stack.UpdatedBy
	if username == "" {
		username = stack.CreatedBy
	}

	sources := make(map[portainer.SourceID]*portainer.Source)
	denied := ""
	err := r.store.ViewTx(func(tx dataservices.DataStoreTx) error {
		if username == "" {
			denied = "No user is recorded as having changed this stack, so its Vault access cannot be checked"
			return nil
		}

		user, err := tx.User().UserByUsername(username)
		if tx.IsErrObjectNotFound(err) {
			denied = fmt.Sprintf("The user who last changed this stack (%s) no longer exists", username)
			return nil
		} else if err != nil {
			return err
		}

		memberships, err := tx.TeamMembership().TeamMembershipsByUserID(user.ID)
		if err != nil {
			return err
		}
		userContext := sourceDS.NewUserContext(user, memberships)

		for _, mapping := range stack.SecretMappings {
			if _, ok := sources[mapping.SourceID]; ok {
				continue
			}

			src, err := tx.Source().Read(userContext, mapping.SourceID)
			if tx.IsErrObjectNotFound(err) || errors.Is(err, sourceDS.ErrNotEnoughPermission) {
				denied = fmt.Sprintf("The user who last changed this stack (%s) can no longer use this Vault source", username)
				continue
			} else if err != nil {
				return err
			}

			if src.Type != portainer.SourceTypeVault || src.Vault == nil {
				denied = "The source is not a Vault source"
				continue
			}

			sources[mapping.SourceID] = src
		}

		return nil
	})

	return sources, denied, err
}

// observe reads the versions of one path, or a fingerprint of its values when Vault keeps no
// versions or the token may not read metadata
func (r *Reconciler) observe(ctx context.Context, src *portainer.Source, path string) observation {
	versions, err := r.readVersions(ctx, src.Vault, path)
	if err == nil {
		return observation{versions: versions}
	}

	code, _ := secrets.VaultStatusCode(err)
	if !errors.Is(err, secrets.ErrNoVaultVersions) && code != http.StatusForbidden {
		return failed(err)
	}

	values, err := r.readValues(ctx, src.Vault, path)
	if err != nil {
		return failed(err)
	}

	return observation{fingerprint: secrets.FingerprintValues(values)}
}

// failed classifies a read error: Vault refusing the path or not having it is lasting, the rest may pass
func failed(err error) observation {
	msg := err.Error()
	if len(msg) > maxErrorLength {
		msg = msg[:maxErrorLength] + "…"
	}

	if _, ok := errors.AsType[*secrets.VaultSecretDeletedError](err); ok {
		return observation{state: portainer.StackSecretSyncRevoked, err: msg}
	}

	switch code, _ := secrets.VaultStatusCode(err); code {
	case http.StatusForbidden, http.StatusNotFound:
		return observation{state: portainer.StackSecretSyncRevoked, err: msg}
	default:
		return observation{state: portainer.StackSecretSyncError, err: msg}
	}
}

// apply writes the observations into the record. Failed checks keep what the last good check
// saw, so an outage never reads as a change or an empty secret.
func (r *Reconciler) apply(record *portainer.StackSecretSync, keys []pathKey, observations map[pathKey]observation, startSeq uint64) {
	now := r.now().Unix()
	transient := false

	r.mu.Lock()
	deployedSince := make(map[pathKey]bool, len(keys))
	for _, key := range keys {
		deployedSince[key] = r.deployedSeq[key] > startSeq
	}
	r.mu.Unlock()

	paths := make([]portainer.StackSecretSyncPath, 0, len(keys))
	for _, key := range keys {
		entry := portainer.StackSecretSyncPath{SourceID: key.sourceID, Path: key.path}
		prev := findPath(record, key.sourceID, key.path)
		if prev != nil {
			entry = *prev
		}

		if deployedSince[key] {
			// Deployed while this check read Vault: keep what the deployment recorded, which
			// the next check compares against. Its record may still be queued.
			if entry.State == "" {
				entry.State = portainer.StackSecretSyncPending
			}
			paths = append(paths, entry)
			continue
		}
		entry.LastCheckedAt = now

		obs := observations[key]
		switch {
		case obs.state != "":
			entry.State = obs.state
			entry.Error = obs.err
			transient = transient || obs.state == portainer.StackSecretSyncError
		case obs.versions != nil:
			entry.ObservedVersions = obs.versions
			if entry.DeployedVersions == nil {
				// No deployment recorded since sync started: take what Vault holds now as deployed
				entry.DeployedVersions = maps.Clone(obs.versions)
				entry.Baseline = portainer.StackSecretSyncBaselineFirstCheck
			}
			entry.State = stateOf(maps.Equal(entry.DeployedVersions, obs.versions))
			entry.LastSyncedAt = now
			entry.Error = ""
		default:
			entry.ObservedVersions = nil
			entry.State = stateOf(r.sameFingerprint(record.StackID, key, obs.fingerprint, &entry))
			entry.LastSyncedAt = now
			entry.Error = ""
		}

		paths = append(paths, entry)
	}

	record.Paths = paths
	record.LastCheckedAt = now
	if transient {
		record.Failures++
		record.NextCheckAt = r.now().Add(r.backoff(record.Failures)).Unix()
	} else {
		record.Failures = 0
		record.NextCheckAt = r.now().Add(r.interval).Unix()
	}
}

// sameFingerprint compares with the deployed fingerprint, taking the first one seen as the
// baseline when no deployment was recorded in this process
func (r *Reconciler) sameFingerprint(stackID portainer.StackID, key pathKey, fingerprint string, entry *portainer.StackSecretSyncPath) bool {
	key.stackID = stackID

	r.mu.Lock()
	defer r.mu.Unlock()

	deployed, ok := r.fingerprints[key]
	if !ok {
		r.fingerprints[key] = fingerprint
		entry.Baseline = portainer.StackSecretSyncBaselineFirstCheck
		entry.DeployedVersions = nil

		return true
	}

	return deployed == fingerprint
}

// backoff doubles from firstRetryDelay up to the interval, with 20% jitter either way
func (r *Reconciler) backoff(failures int) time.Duration {
	delay := r.interval
	if failures < 16 {
		delay = min(r.interval, firstRetryDelay<<(failures-1))
	}

	jitter := 0.8 + 0.4*rand.Float64() //nolint:gosec // jitter, not security
	return time.Duration(float64(delay) * jitter)
}

func stateOf(same bool) portainer.StackSecretSyncState {
	if same {
		return portainer.StackSecretSyncSynced
	}

	return portainer.StackSecretSyncChanged
}

// mappingPaths returns the distinct Vault sources and paths of the stack's mappings, in order
func mappingPaths(stack *portainer.Stack) []pathKey {
	keys := make([]pathKey, 0, len(stack.SecretMappings))
	for _, mapping := range stack.SecretMappings {
		key := pathKey{stackID: stack.ID, sourceID: mapping.SourceID, path: deployments.SecretSyncPath(mapping.Path)}
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}

	return keys
}

func readRecord(tx dataservices.DataStoreTx, stackID portainer.StackID) (*portainer.StackSecretSync, error) {
	record, err := tx.StackSecretSync().Read(stackID)
	if tx.IsErrObjectNotFound(err) {
		return &portainer.StackSecretSync{StackID: stackID}, nil
	}

	return record, err
}

func findPath(record *portainer.StackSecretSync, sourceID portainer.SourceID, path string) *portainer.StackSecretSyncPath {
	for i := range record.Paths {
		if record.Paths[i].SourceID == sourceID && record.Paths[i].Path == path {
			return &record.Paths[i]
		}
	}

	return nil
}
