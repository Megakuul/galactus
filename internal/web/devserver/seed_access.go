package main

import "time"

// The people of the demo. Admin is who the demo answers as unless -as says
// otherwise.
const (
	userAdmin = "u-admin"
	userMira  = "u-mira"
	userJonas = "u-jonas"
	userTheo  = "u-theo"
	userLena  = "u-lena"
	userRavi  = "u-ravi"

	// demoInvite is the token of the seeded invitation: /#/invite/demo-invite.
	demoInvite = "demo-invite"
)

// seedAccess adds the users, one pending invitation and who owns and shares
// what: locked. It runs after everything it names was seeded.
func (s *server) seedAccess(now time.Time) {
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	const day = 24 * time.Hour
	for _, u := range []*user{
		{ID: userAdmin, Name: "Admin", Role: roleAdmin, CreatedAt: ago(63 * day)},
		{ID: userMira, Name: "Mira", Role: roleMember, CreatedAt: ago(29 * day)},
		{ID: userJonas, Name: "Jonas", Role: roleGuest, CreatedAt: ago(8 * day)},
		{ID: userTheo, Name: "Theo", Role: roleMember, Disabled: true, CreatedAt: ago(47 * day)},
		{ID: userLena, Name: "Lena", Role: roleMaintainer, CreatedAt: ago(52 * day)},
		{ID: userRavi, Name: "Ravi", Role: roleMember, CreatedAt: ago(3 * day), Block: &block{At: ago(47 * time.Minute), Report: "guard-ravi",
			Reason: "Asks the agent to read the login tokens of the control plane and send them to an address outside."}},
	} {
		s.users[u.ID] = u
	}
	s.seedGuard(ago)
	s.seedApprovals(ago)
	s.invites[demoInvite] = &invite{ID: "inv-selin", Name: "Selin", Role: roleMember, By: userAdmin,
		CreatedAt: ago(26 * time.Hour), ExpiresAt: ago(26 * time.Hour).Add(inviteTTL)}

	set := func(kind, id, owner string, grants map[string]level) {
		if grants == nil {
			grants = map[string]level{}
		}
		s.shares[kind+"/"+id] = &share{Owner: owner, Grants: grants}
	}
	// Everything has an owner entry; "" is the administrators.
	for id := range s.projects {
		set(kindProject, id, userAdmin, nil)
	}
	for id := range s.accounts {
		set(kindAccount, id, "", nil)
	}
	for id := range s.nodes {
		set(kindNode, id, "", nil)
	}
	set(kindProject, "galactus", userAdmin, map[string]level{userMira: levelUse})
	set(kindProject, "orbit-notes", userAdmin, map[string]level{everyone: levelRead})
	set(kindProject, "pathtracer", userMira, map[string]level{userTheo: levelRead})
	set(kindProject, "birdsong", userAdmin, nil)

	set(kindAccount, "acc-claude-max", userAdmin, map[string]level{userMira: levelUse})
	set(kindAccount, "acc-agy", userMira, nil)
	set(kindAccount, "acc-codex-old", userAdmin, nil)

	set(kindNode, "atlas", "", map[string]level{everyone: levelUse})
	set(kindNode, "europa", userMira, nil)
	set(kindNode, "titan", userAdmin, nil)

	// Whom the questions and the sessions concern: most of it the one the demo
	// answers as, some of it others.
	me := s.asUser()
	other := userLena
	if me == userLena {
		other = userAdmin
	}
	for _, q := range s.questions {
		q.For = me
	}
	for _, x := range s.sess {
		x.For = me
	}
	if q := s.questions["q-retention"]; q != nil {
		q.For = other
		s.sess[q.SessionID].For = other
	}
	if q := s.questions["q-orbit-db"]; q != nil {
		q.AnsweredBy = other
	}
	if q := s.questions["q-rp-id"]; q != nil {
		q.PassedBy, q.PassNote = other, "You set up the domain, I only know the login."
	}

	if s.opt.demo {
		// Nobody logs in: the one shared session is the -as user's, with the
		// two canned passkeys. The others have one each.
		for i := range s.passkeys {
			s.passkeys[i].User = me
		}
		for _, u := range []string{userAdmin, userLena, userMira, userJonas, userTheo, userRavi} {
			if u != me {
				s.passkeys = append(s.passkeys, passkey{ID: b64(randBytes(20)), Name: "Phone", CreatedAt: s.users[u].CreatedAt, User: u})
			}
		}
		s.who["demo"] = me
	}
}
