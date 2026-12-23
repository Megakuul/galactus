package core

// GitIdentity is who a commit is made as.
type GitIdentity struct {
	Name  string
	Email string
	// SigningKey is the public half of the key the commits are signed with,
	// as in an authorized_keys file; "" leaves them unsigned.
	SigningKey string
}

// UserGit is what a user chose for the commits agents make on their request.
// Without a name and an address the installation's identity applies.
type UserGit struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	// Sign: commits are signed with the user's key.
	Sign bool `json:"sign"`
	// PublicKey is the public half of the user's signing key, "" for none.
	// The private half never leaves galactusd.
	PublicKey string `json:"public_key"`
}

// GitHubAccount is a further GitHub token beside the main one, and whose
// repositories it is used for. The token itself is never part of it.
type GitHubAccount struct {
	ID string `json:"id"`
	// Login is the GitHub user the token belongs to.
	Login string `json:"login"`
	// Owners are the users and organisations whose repositories are reached
	// with this token.
	Owners []string `json:"owners"`
}
