package ext

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
)

type sourceReservation struct {
	scope     Scope
	root      string
	release   func()
	borrowers int
	closing   bool
}

var sourceReservations = struct {
	sync.Mutex
	items map[string]*sourceReservation
}{items: map[string]*sourceReservation{}}

// ReserveSourceEffect is host-only: it acquires/checks recovery before the host
// creates its own receipt, then binds a random continuation token to one exact
// capability scope/root. The token conveys no placement authority by itself.
func ReserveSourceEffect(ctx context.Context, scope Scope, root string) (string, func(), error) {
	if err := scope.Validate(); err != nil {
		return "", nil, err
	}
	canonical, err := sourceEffectCanonical(root)
	if err != nil {
		return "", nil, err
	}
	release, err := AcquireSourceEffect(ctx, canonical)
	if err != nil {
		return "", nil, err
	}
	var entropy [32]byte
	if _, err = rand.Read(entropy[:]); err != nil {
		release()
		return "", nil, err
	}
	token := hex.EncodeToString(entropy[:])
	reservation := &sourceReservation{scope: scope, root: canonical, release: release}
	sourceReservations.Lock()
	sourceReservations.items[token] = reservation
	sourceReservations.Unlock()
	var once sync.Once
	return token, func() {
		once.Do(func() {
			sourceReservations.Lock()
			reservation.closing = true
			done := reservation.borrowers == 0
			if done {
				delete(sourceReservations.items, token)
			}
			sourceReservations.Unlock()
			if done {
				release()
			}
		})
	}, nil
}

// BorrowSourceEffect continues an already admitted host effect without checking
// the owning operation's newly-created receipt or reacquiring its lease. A
// guest-provided token is useful only with exact operator-bound scope/root.
func BorrowSourceEffect(scope Scope, root, token string) (func(), error) {
	canonical, err := sourceEffectCanonical(root)
	if err != nil {
		return nil, err
	}
	sourceReservations.Lock()
	r := sourceReservations.items[token]
	if r == nil || r.closing || r.scope != scope || r.root != canonical {
		sourceReservations.Unlock()
		return nil, errors.New("source reservation unavailable for scope/root")
	}
	r.borrowers++
	sourceReservations.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			sourceReservations.Lock()
			r.borrowers--
			done := r.closing && r.borrowers == 0
			if done {
				delete(sourceReservations.items, token)
			}
			sourceReservations.Unlock()
			if done {
				r.release()
			}
		})
	}, nil
}
