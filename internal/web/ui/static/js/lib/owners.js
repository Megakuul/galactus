// The owners a GitHub token is for, as typed: "acme, ada" or one per word.

export function ownerList(text) {
  const seen = new Set();
  return String(text || '').split(/[\s,;]+/)
    // People paste the address of the profile or of a repository.
    .map((o) => o.replace(/^(https?:\/\/)?(www\.)?github\.com\//i, '').replace(/^@/, '').split('/')[0])
    .filter((o) => o && !seen.has(o.toLowerCase()) && seen.add(o.toLowerCase()));
}

/**
 * GitHub's form for a new app, filled in with what Galactus needs. An app of
 * an organisation is made in the organisation's settings.
 */
export function newAppURL(org) {
  const where = org ? `organizations/${encodeURIComponent(org)}/settings` : 'settings';
  return `https://github.com/${where}/apps/new?` + new URLSearchParams({
    url: 'https://github.com/megakuul/galactus',
    public: 'false',
    webhook_active: 'false',
    contents: 'write',
    pull_requests: 'write',
    administration: 'write',
  });
}
