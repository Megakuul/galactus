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

// GitHubAccount is a further way to GitHub beside the main token, and whose
// repositories it is used for: a token, or a GitHub App. The token or the
// app's key is never part of it.
type GitHubAccount struct {
	ID string `json:"id"`
	// Login is the GitHub user the token belongs to, or the app's name.
	Login string `json:"login"`
	// Owners are the users and organisations whose repositories are reached
	// with this account. Those of an app are where it is installed.
	Owners []string `json:"owners"`
	// App is set for a GitHub App.
	App *GitHubApp `json:"app,omitempty"`
}

// GitHubApp is what GitHub said about an app when it was last asked.
type GitHubApp struct {
	// AppID is the app's ID or its client ID, as the user entered it.
	AppID string `json:"app_id"`
	// URL is the app's page on GitHub.
	URL           string               `json:"url"`
	Installations []GitHubInstallation `json:"installations"`
}

// GitHubInstallation is a user or an organisation that installed an app.
type GitHubInstallation struct {
	ID    int64  `json:"id"`
	Owner string `json:"owner"`
	// Personal: Owner is a user, not an organisation.
	Personal  bool `json:"personal"`
	Suspended bool `json:"suspended"`
	// Missing are the permissions Galactus needs and was not given here,
	// e.g. "Contents: write".
	Missing []string `json:"missing"`
	// UpdatedAt changes when the permissions do.
	UpdatedAt string `json:"updated_at"`
}
