package server

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/neonjelly-co/superit-drive/internal/members"
	"github.com/neonjelly-co/superit-drive/internal/text"
)

// The headers a signed-in request carries. The reverse proxy in front of the Drive signs people in, removes any copies
// a browser sent, and adds these.
//
// The Drive identifies the person by UserIDHeader alone and takes email and display name from the list.
// Project admin privileges require agreement between the proxy and this list.
const (
	// SecretHeader carries the secret the reverse proxy adds to every signed-in request (DRIVE_HEADER_SECRET).
	SecretHeader = "Drive-Secret"
	// UserIDHeader carries the member's stable user id from the platform.
	UserIDHeader = "Remote-User-Id"
	// RoleHeader carries the member's project role as seen by the proxy.
	RoleHeader = "Remote-Role"
)

// refusal is why a request was refused before anything else happened.
type refusal struct {
	status  int
	message text.Message
}

var (
	refusedSecret = refusal{http.StatusForbidden, notThroughSignIn}
	refusedNoUser = refusal{http.StatusForbidden, noOneSignedIn}
	refusedMember = refusal{http.StatusForbidden, notAMember}
)

// identify says who is asking. A request without the right secret is refused whatever its identity headers say: only
// the reverse proxy knows the secret, so only it can vouch for them.
//
// Each of the three headers must come once. A proxy set up to add the user id, instead of replacing what the browser
// sent, would put the browser's own value first: with two there is no telling whose is whose, so nobody is signed in.
func (s *Server) identify(r *http.Request) (members.Member, *refusal) {
	if len(r.Header.Values(SecretHeader)) != 1 {
		return members.Member{}, &refusedSecret
	}
	if len(r.Header.Values(UserIDHeader)) != 1 {
		return members.Member{}, &refusedNoUser
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get(SecretHeader)), []byte(s.secret)) != 1 {
		return members.Member{}, &refusedSecret
	}
	userID := strings.TrimSpace(r.Header.Get(UserIDHeader))
	if userID == "" {
		return members.Member{}, &refusedNoUser
	}
	m, ok := s.members.Current().Lookup(userID)
	if !ok {
		return members.Member{}, &refusedMember
	}
	// Readers can reload independently. Limit only this copy, preserving explicit grants by user ID.
	roles := r.Header.Values(RoleHeader)
	if len(roles) != 1 {
		return members.Member{}, &refusedNoUser
	}
	role := members.Role(roles[0])
	if role != members.RoleAdmin && role != members.RoleMember {
		return members.Member{}, &refusedNoUser
	}
	if role == members.RoleMember {
		m.Role = members.RoleMember
	}
	return m, nil
}
