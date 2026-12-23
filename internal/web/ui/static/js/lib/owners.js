// The owners a GitHub token is for, as typed: "acme, ada" or one per word.

export function ownerList(text) {
  const seen = new Set();
  return String(text || '').split(/[\s,;]+/)
    // People paste the address of the profile or of a repository.
    .map((o) => o.replace(/^(https?:\/\/)?(www\.)?github\.com\//i, '').replace(/^@/, '').split('/')[0])
    .filter((o) => o && !seen.has(o.toLowerCase()) && seen.add(o.toLowerCase()));
}
