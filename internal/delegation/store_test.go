package delegation

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/github/gh-aw-mcpg/internal/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestStore(t *testing.T) (*Store, *Envelope) {
	t.Helper()
	envelope := validEnvelope()
	store, err := NewStore(envelope, 1)
	require.NoError(t, err)
	return store, envelope
}

func TestLabelHandlesSortedSnapshot(t *testing.T) {
	t.Parallel()

	store, _ := newTestStore(t)
	a := assert.New(t)
	a.Equal([]string{}, store.LabelHandles("run", "entry"))

	store.byLabel[labelKey("run", "entry")] = map[string]*Identity{
		"b": {Handle: "b"},
		"a": {Handle: "a"},
	}
	a.Equal([]string{"a", "b"}, store.LabelHandles("run", "entry"))
}

func validRequest() CreateOrConfirmRequest {
	return CreateOrConfirmRequest{
		RequestCore: RequestCore{
			RunID:                    "run-123",
			EnclaveBackend:           "awf-enclave",
			EnclaveEntryID:           "entry-1",
			InvocationID:             "inv-1",
			Repository:               "github/gh-aw",
			ToolPolicy:               ToolPolicyGitHubRepositoryReadV1,
			SchemaHash:               "sha256:abc",
			AdmittedDefaultBranchSHA: "deadbeef",
		},
		RequestedTTL:   time.Minute,
		IdempotencyKey: "idem-1",
	}
}

func TestCreateOrConfirm_CreatesThenConfirmsIdenticalBinding(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()

	created, err := store.CreateOrConfirm(req)
	require.NoError(t, err)
	assert.NotEmpty(t, created.Handle)
	assert.NotEmpty(t, created.ExecutorBearer)
	assert.Equal(t, "github/gh-aw", created.Repository)
	assert.Equal(t, ToolPolicyGitHubRepositoryReadV1, created.ToolPolicy)
	assert.Equal(t, "deadbeef", created.AdmittedDefaultBranchSHA)
	assert.ElementsMatch(t, []string{"list_issues", "issue_read"}, created.Tools)

	confirmed, err := store.CreateOrConfirm(req)
	require.NoError(t, err)
	assert.Equal(t, created.Handle, confirmed.Handle)
	assert.Equal(t, created.ExecutorBearer, confirmed.ExecutorBearer)
	assert.Equal(t, created.ExpiresAt, confirmed.ExpiresAt)
	assert.Equal(t, created.AdmittedDefaultBranchSHA, confirmed.AdmittedDefaultBranchSHA)
}

func TestCreateOrConfirm_MismatchIsTerminalAndRevokesPartialState(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()

	created, err := store.CreateOrConfirm(req)
	require.NoError(t, err)

	mismatched := req
	mismatched.Repository = "github/gh-aw-firewall" // same idempotency key, different repo

	_, err = store.CreateOrConfirm(mismatched)
	require.Error(t, err)

	// The original identity must have been revoked as part of the terminal
	// mismatch, so it can no longer authorize anything.
	require.Error(t, store.Authorize(created.ExecutorBearer, req.RunID, req.EnclaveBackend, req.Repository, "issue_read"))

	// Replaying the original binding must not silently renew the revoked
	// identity.
	_, err = store.CreateOrConfirm(req)
	assert.Error(t, err)
}

func TestCreateOrConfirm_DifferentRequestedTTLIsTerminalMismatchAndRevokes(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()
	req.RequestedTTL = 2 * time.Minute

	created, err := store.CreateOrConfirm(req)
	require.NoError(t, err)

	mismatched := req
	mismatched.RequestedTTL = 3 * time.Minute

	_, err = store.CreateOrConfirm(mismatched)
	require.Error(t, err)

	require.Error(t, store.Authorize(created.ExecutorBearer, req.RunID, req.EnclaveBackend, req.Repository, "issue_read"))
}

func TestCreateOrConfirm_RejectsOutsideEnvelope(t *testing.T) {
	store, _ := newTestStore(t)

	cases := map[string]func(*CreateOrConfirmRequest){
		"wrong run":          func(r *CreateOrConfirmRequest) { r.RunID = "other-run" },
		"wrong backend":      func(r *CreateOrConfirmRequest) { r.EnclaveBackend = "other-backend" },
		"unlisted repo":      func(r *CreateOrConfirmRequest) { r.Repository = "someone-else/private-repo" },
		"noncanonical repo":  func(r *CreateOrConfirmRequest) { r.Repository = "GitHub/gh-aw" },
		"wrong tool policy":  func(r *CreateOrConfirmRequest) { r.ToolPolicy = "github-repository-write-v1" },
		"unlisted schema":    func(r *CreateOrConfirmRequest) { r.SchemaHash = "sha256:unknown" },
		"ttl over cap":       func(r *CreateOrConfirmRequest) { r.RequestedTTL = time.Hour },
		"missing entry id":   func(r *CreateOrConfirmRequest) { r.EnclaveEntryID = "" },
		"missing idem key":   func(r *CreateOrConfirmRequest) { r.IdempotencyKey = "" },
		"missing invocation": func(r *CreateOrConfirmRequest) { r.InvocationID = "" },
		"missing schema":     func(r *CreateOrConfirmRequest) { r.SchemaHash = "" },
		"invocation deadline elapsed": func(r *CreateOrConfirmRequest) {
			r.InvocationExpiresAt = time.Now().Add(-time.Minute)
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			req := validRequest()
			mutate(&req)
			_, err := store.CreateOrConfirm(req)
			assert.Error(t, err, "expected request outside envelope to be denied")
		})
	}
}

func TestCreateOrConfirm_ConcurrentSameKeyIsAtomic(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()

	const n = 50
	handles := make([]string, n)
	errs := make([]error, n)
	done := make(chan int, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			result, err := store.CreateOrConfirm(req)
			errs[i] = err
			if err == nil {
				handles[i] = result.Handle
			}
			done <- i
		}(i)
	}
	for i := 0; i < n; i++ {
		<-done
	}
	for i := 0; i < n; i++ {
		require.NoError(t, errs[i])
	}
	first := handles[0]
	for i := 1; i < n; i++ {
		assert.Equal(t, first, handles[i], "concurrent create/confirm for the same key must converge on one identity")
	}
}

func TestCreateOrConfirm_DifferentIdempotencyKeysSameInvocationConfirmsInsteadOfDuplicating(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()

	created, err := store.CreateOrConfirm(req)
	require.NoError(t, err)

	retry := req
	retry.IdempotencyKey = "a-completely-different-idempotency-key"
	confirmed, err := store.CreateOrConfirm(retry)
	require.NoError(t, err, "a retry for the same invocation with a different idempotency key must confirm, not error")
	assert.Equal(t, created.Handle, confirmed.Handle, "one invocation must never produce a second identity merely because the idempotency key changed")
	assert.Equal(t, created.ExecutorBearer, confirmed.ExecutorBearer)
}

func TestCreateOrConfirm_DifferentIdempotencyKeyWithMismatchedBindingIsTerminal(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()

	created, err := store.CreateOrConfirm(req)
	require.NoError(t, err)

	mismatched := req
	mismatched.IdempotencyKey = "a-different-key"
	mismatched.Repository = "github/gh-aw-firewall" // different binding, different idempotency key

	_, err = store.CreateOrConfirm(mismatched)
	require.Error(t, err, "a mismatched binding must be denied even under a different idempotency key")

	require.Error(t, store.Authorize(created.ExecutorBearer, req.RunID, req.EnclaveBackend, req.Repository, "issue_read"),
		"the original identity must have been revoked as part of the terminal mismatch")
}

func TestCreateOrConfirm_BoundedDynamicSchemaHashAdmission(t *testing.T) {
	envelope := validEnvelope()
	envelope.AllowedSchemaHashes = nil
	envelope.MaxDynamicSchemaHashes = 2
	store, err := NewStore(envelope, 1)
	require.NoError(t, err)

	first := validRequest()
	first.SchemaHash = "sha256:dynamic-1"
	_, err = store.CreateOrConfirm(first)
	require.NoError(t, err)

	second := validRequest()
	second.InvocationID = "inv-2"
	second.IdempotencyKey = "idem-2"
	second.SchemaHash = "sha256:dynamic-2"
	_, err = store.CreateOrConfirm(second)
	require.NoError(t, err)

	// A third distinct schema hash exceeds the bound and must be denied.
	third := validRequest()
	third.InvocationID = "inv-3"
	third.IdempotencyKey = "idem-3"
	third.SchemaHash = "sha256:dynamic-3"
	_, err = store.CreateOrConfirm(third)
	require.Error(t, err, "a third distinct dynamic schema hash must exceed the bound")

	// Reusing an already-admitted hash for a new invocation still works: the
	// bound is on distinct hashes, not on identities.
	fourth := validRequest()
	fourth.InvocationID = "inv-4"
	fourth.IdempotencyKey = "idem-4"
	fourth.SchemaHash = "sha256:dynamic-1"
	_, err = store.CreateOrConfirm(fourth)
	assert.NoError(t, err)
}

func TestAuthorize_RejectsWrongRepoWrongToolWrongRunAndReplay(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()
	created, err := store.CreateOrConfirm(req)
	require.NoError(t, err)

	assert.NoError(t, store.Authorize(created.ExecutorBearer, req.RunID, req.EnclaveBackend, req.Repository, "issue_read"))
	require.Error(t, store.Authorize(created.Handle, req.RunID, req.EnclaveBackend, req.Repository, "issue_read"), "control-plane handles must not authorize executor requests")
	require.Error(t, store.Authorize(created.ExecutorBearer, req.RunID, req.EnclaveBackend, "github/gh-aw-firewall", "issue_read"), "wrong repository must be rejected")
	require.Error(t, store.Authorize(created.ExecutorBearer, req.RunID, req.EnclaveBackend, req.Repository, "list_repositories"), "wrong/unscoped tool must be rejected")
	require.Error(t, store.Authorize(created.ExecutorBearer, "other-run", req.EnclaveBackend, req.Repository, "issue_read"), "wrong run must be rejected")
	require.Error(t, store.Authorize("unknown-bearer", req.RunID, req.EnclaveBackend, req.Repository, "issue_read"), "unknown/replayed bearer must be rejected")

	require.NoError(t, store.Revoke(created.Handle))
	assert.Error(t, store.Authorize(created.ExecutorBearer, req.RunID, req.EnclaveBackend, req.Repository, "issue_read"), "revoked identity must be rejected")
}

func TestAuthorize_DenialLogDoesNotHoldStoreLock(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()
	created, err := store.CreateOrConfirm(req)
	require.NoError(t, err)

	t.Setenv("DEBUG", "delegation:store")
	previousLogger := logStore
	logStore = logger.New("delegation:store")
	t.Cleanup(func() { logStore = previousLogger })
	require.True(t, logStore.Enabled())

	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	previousStderr := os.Stderr
	os.Stderr = writer
	done := make(chan error, 1)
	t.Cleanup(func() {
		_ = reader.Close()
		assert.ErrorContains(t, <-done, "tool is outside the delegated policy")
		os.Stderr = previousStderr
		_ = writer.Close()
	})

	go func() {
		done <- store.Authorize(created.ExecutorBearer, req.RunID, req.EnclaveBackend, req.Repository, strings.Repeat("x", 1<<20))
	}()

	started := make(chan error, 1)
	go func() {
		var b [1]byte
		_, err := reader.Read(b[:])
		started <- err
	}()
	select {
	case err := <-started:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("authorization log did not start")
	}

	select {
	case err := <-done:
		done <- err
		t.Fatal("authorization returned before the log sink was unblocked")
	default:
	}
	locked := store.mu.TryLock()
	if locked {
		store.mu.Unlock()
	}
	assert.True(t, locked, "authorization must release the store lock before writing its denial log")
}

func TestAuthorizeExecutor_ReturnsIdentityHandleForIsolation(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()
	created, err := store.CreateOrConfirm(req)
	require.NoError(t, err)

	handle, err := store.AuthorizeExecutor(created.ExecutorBearer, req.Repository, "issue_read")
	require.NoError(t, err)
	assert.Equal(t, created.Handle, handle, "AuthorizeExecutor must expose the identity's own handle so callers can bind a delegation-specific isolation context instead of falling back to a shared identity")

	_, err = store.AuthorizeExecutor("unknown-bearer", req.Repository, "issue_read")
	assert.Error(t, err)
}

func TestHasLiveExecutorBearerTracksRevocation(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()
	created, err := store.CreateOrConfirm(req)
	require.NoError(t, err)

	assert.True(t, store.HasLiveExecutorBearer(created.ExecutorBearer))
	assert.True(t, store.HasLiveExecutorBearer("Bearer "+created.ExecutorBearer))
	assert.False(t, store.HasLiveExecutorBearer(created.Handle), "control handles must not be accepted as executor bearers")

	require.NoError(t, store.Revoke(created.Handle))
	assert.False(t, store.HasLiveExecutorBearer(created.ExecutorBearer))
	assert.False(t, store.HasLiveExecutorBearer("Bearer "+created.ExecutorBearer))
}

func TestHasLiveExecutorBearer_FalseWhenRecoveryIncompleteOrEnvelopeExpired(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()
	created, err := store.CreateOrConfirm(req)
	require.NoError(t, err)

	store.mu.Lock()
	store.recoveryIncomplete = true
	store.mu.Unlock()
	assert.False(t, store.HasLiveExecutorBearer(created.ExecutorBearer), "recovery-incomplete stores must never report a live bearer")
	store.markReconciled()

	store.mu.Lock()
	store.envelope.ExpiresAt = time.Now().Add(-time.Minute)
	store.mu.Unlock()
	assert.False(t, store.HasLiveExecutorBearer(created.ExecutorBearer), "an expired envelope must never report a live bearer")
}

func TestAuthorize_BearerPrefixIsStrippedBeforeLookup(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()
	created, err := store.CreateOrConfirm(req)
	require.NoError(t, err)

	for _, tt := range []struct {
		name   string
		prefix string
		valid  bool
	}{
		{name: "bare", valid: true},
		{name: "bearer", prefix: "Bearer ", valid: true},
		{name: "lowercase", prefix: "bearer "},
		{name: "uppercase", prefix: "BEARER "},
		{name: "extra space", prefix: "Bearer  "},
		{name: "tab", prefix: "Bearer\t"},
		{name: "leading space", prefix: " Bearer "},
		{name: "repeated prefix", prefix: "Bearer " + "Bearer "},
		{name: "token scheme", prefix: "token "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bearer := tt.prefix + created.ExecutorBearer
			assert.Equal(t, tt.valid, store.HasLiveExecutorBearer(bearer))
			handle, err := store.AuthorizeExecutor(bearer, req.Repository, "issue_read")
			if tt.valid {
				require.NoError(t, err)
				assert.Equal(t, created.Handle, handle)
				assert.NoError(t, store.Authorize(bearer, req.RunID, req.EnclaveBackend, req.Repository, "issue_read"))
			} else {
				require.Error(t, err)
				assert.Empty(t, handle)
				assert.Error(t, store.Authorize(bearer, req.RunID, req.EnclaveBackend, req.Repository, "issue_read"))
			}
		})
	}
}

func TestAuthorize_RejectsRecoveryIncompleteAndExpiredEnvelope(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()
	created, err := store.CreateOrConfirm(req)
	require.NoError(t, err)

	store.mu.Lock()
	store.recoveryIncomplete = true
	store.mu.Unlock()
	require.Error(t, store.Authorize(created.ExecutorBearer, req.RunID, req.EnclaveBackend, req.Repository, "issue_read"), "authorize must fail closed while recovery is incomplete")
	store.markReconciled()

	store.mu.Lock()
	store.envelope.ExpiresAt = time.Now().Add(-time.Minute)
	store.mu.Unlock()
	assert.Error(t, store.Authorize(created.ExecutorBearer, req.RunID, req.EnclaveBackend, req.Repository, "issue_read"), "authorize must reject once the envelope has expired")
}

func TestNewStore_RejectsInvalidEnvelope(t *testing.T) {
	_, err := NewStore(&Envelope{}, 1)
	assert.Error(t, err, "an envelope that fails Validate must be rejected by NewStore")
}

func TestAdmitSchemaHashLocked_RejectsUnlistedHashUnderClosedSet(t *testing.T) {
	store, _ := newTestStore(t)

	store.mu.Lock()
	admitted := store.admitSchemaHashLocked("sha256:not-in-closed-set")
	store.mu.Unlock()

	assert.False(t, admitted, "a hash outside a closed AllowedSchemaHashes set must never be admitted, even dynamically")
}

func TestExpiry_AutomaticAndExplicit(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()

	base := time.Now()
	created, err := store.createOrConfirmAt(req, base)
	require.NoError(t, err)

	// Well before expiry: still authorized.
	assert.NoError(t, store.Authorize(created.ExecutorBearer, req.RunID, req.EnclaveBackend, req.Repository, "issue_read"))

	// After the TTL elapses, cleanup happens lazily on the next store access.
	// Expiry is terminal for this idempotency key and cannot renew the
	// delegation.
	_, err = store.createOrConfirmAt(validRequest(), base.Add(2*time.Minute))
	require.Error(t, err)

	err = store.Authorize(created.ExecutorBearer, req.RunID, req.EnclaveBackend, req.Repository, "issue_read")
	assert.Error(t, err, "expired identity must not continue a session")
}

func TestNewStore_ClonesAllowedOwnersDefensively(t *testing.T) {
	envelope := validEnvelope()
	envelope.AllowedOwners = []string{"github"}
	store, err := NewStore(envelope, 1)
	require.NoError(t, err)

	// Mutate the original slice passed to NewStore
	envelope.AllowedOwners[0] = "mutated-owner"

	// The store's internal copy must remain "github"
	req := validRequest()
	req.Repository = "github/gh-aw"
	_, err = store.CreateOrConfirm(req)
	require.NoError(t, err, "mutating original envelope.AllowedOwners must not affect store policy")

	reqMutated := validRequest()
	reqMutated.InvocationID = "inv-2"
	reqMutated.IdempotencyKey = "idem-2"
	reqMutated.Repository = "mutated-owner/repo"
	_, err = store.CreateOrConfirm(reqMutated)
	assert.Error(t, err, "mutated owner must not be admitted by store")
}

func TestRevoke_IsIdempotent(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()
	created, err := store.CreateOrConfirm(req)
	require.NoError(t, err)

	require.NoError(t, store.Revoke(created.Handle))
	require.NoError(t, store.Revoke(created.Handle)) // second revoke of same handle must not error
	require.NoError(t, store.Revoke("never-existed"))
}

func TestRevokeByLabels_RevokesAllMatchingAndIsIdempotent(t *testing.T) {
	store, _ := newTestStore(t)

	reqA := validRequest()
	reqA.InvocationID = "inv-a"
	reqA.IdempotencyKey = "idem-a"
	createdA, err := store.CreateOrConfirm(reqA)
	require.NoError(t, err)

	reqB := validRequest()
	reqB.InvocationID = "inv-b"
	reqB.IdempotencyKey = "idem-b"
	createdB, err := store.CreateOrConfirm(reqB)
	require.NoError(t, err)

	count := store.RevokeByLabels(reqA.RunID, reqA.EnclaveEntryID)
	assert.Equal(t, 2, count)
	require.Error(t, store.Authorize(createdA.ExecutorBearer, reqA.RunID, reqA.EnclaveBackend, reqA.Repository, "issue_read"))
	require.Error(t, store.Authorize(createdB.ExecutorBearer, reqB.RunID, reqB.EnclaveBackend, reqB.Repository, "issue_read"))

	// Idempotent: revoking an already-empty label is a no-op, not an error.
	assert.Equal(t, 0, store.RevokeByLabels(reqA.RunID, reqA.EnclaveEntryID))
}

func TestCreateOrConfirm_RecoveryIncompleteBlocksNewAdmissionsOnly(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()

	// Pre-existing identity (as if reconstructed from disk).
	existing, err := store.CreateOrConfirm(req)
	require.NoError(t, err)

	store.mu.Lock()
	store.recoveryIncomplete = true
	store.mu.Unlock()

	// Confirming the already-known identity must still succeed.
	confirmed, err := store.CreateOrConfirm(req)
	require.NoError(t, err)
	assert.Equal(t, existing.Handle, confirmed.Handle)

	// But a brand-new admission must fail closed until reconciliation.
	newReq := validRequest()
	newReq.InvocationID = "inv-new"
	newReq.IdempotencyKey = "idem-new"
	_, err = store.CreateOrConfirm(newReq)
	require.Error(t, err)

	store.markReconciled()
	assert.False(t, store.IsRecoveryIncomplete())
	_, err = store.CreateOrConfirm(newReq)
	assert.NoError(t, err)
}

func TestCreateOrConfirm_EnvelopeExpiredDeniesEverything(t *testing.T) {
	envelope := validEnvelope()
	envelope.ExpiresAt = time.Now().Add(-time.Minute)
	store, err := NewStore(envelope, 1)
	require.NoError(t, err)

	_, err = store.CreateOrConfirm(validRequest())
	assert.Error(t, err)
}

func TestCreateOrConfirm_BoundsExpiryToPolicyAndInvocationDeadlines(t *testing.T) {
	envelope := validEnvelope()
	base := time.Now()
	envelope.ExpiresAt = base.Add(30 * time.Second)
	store, err := NewStore(envelope, 1)
	require.NoError(t, err)

	req := validRequest()
	req.RequestedTTL = time.Minute
	req.InvocationExpiresAt = base.Add(10 * time.Second)
	created, err := store.createOrConfirmAt(req, base)
	require.NoError(t, err)
	assert.Equal(t, req.InvocationExpiresAt, created.ExpiresAt)

	// The store owns an immutable copy of the compiler envelope.
	envelope.ExpiresAt = base.Add(-time.Second)
	assert.NoError(t, store.Authorize(created.ExecutorBearer, req.RunID, req.EnclaveBackend, req.Repository, "issue_read"))
}

func TestSnapshot_EmptyStoreReturnsEmptyMap(t *testing.T) {
	store, _ := newTestStore(t)

	snap := store.Snapshot()
	assert.NotNil(t, snap)
	assert.Empty(t, snap)
}

func TestSnapshot_ReturnsLiveIdentityAndExcludesExpiredAndRevoked(t *testing.T) {
	store, _ := newTestStore(t)
	base := time.Now()

	// A live identity that should appear in the snapshot.
	live := validRequest()
	created, err := store.createOrConfirmAt(live, base)
	require.NoError(t, err)

	snap := store.Snapshot()
	require.Len(t, snap, 1)
	identity, ok := snap[created.Handle]
	require.True(t, ok, "snapshot must contain the live identity keyed by handle")
	assert.Equal(t, live.RunID, identity.RunID)
	assert.Equal(t, live.Repository, identity.Repository)
	assert.False(t, identity.Revoked)

	// Revoke it: it must no longer appear.
	require.NoError(t, store.Revoke(created.Handle))
	snap = store.Snapshot()
	assert.Empty(t, snap, "revoked identities must be excluded from the snapshot")

	// A second identity that expires must be cleaned up lazily and excluded.
	expiring := validRequest()
	expiring.InvocationID = "inv-expiring"
	expiring.IdempotencyKey = "idem-expiring"
	expiring.RequestedTTL = time.Minute
	// Create an identity whose TTL has already elapsed, then verify Snapshot
	// performs the lazy cleanup itself.
	_, err = store.createOrConfirmAt(expiring, base.Add(-2*time.Minute))
	require.NoError(t, err)
	assert.Empty(t, store.Snapshot(), "expired identities must be excluded from the snapshot")
}

func TestSnapshot_ReturnsDefensiveCopyNotAliasedToInternalState(t *testing.T) {
	store, _ := newTestStore(t)
	req := validRequest()
	created, err := store.CreateOrConfirm(req)
	require.NoError(t, err)

	snap := store.Snapshot()
	identity := snap[created.Handle]
	identity.Repository = "mutated/repo"

	// Mutating the snapshot's copy must not affect the store's internal state.
	snap2 := store.Snapshot()
	assert.Equal(t, req.Repository, snap2[created.Handle].Repository, "Snapshot must return a defensive copy, not a pointer alias")
}
