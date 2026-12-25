// The secrets of projects, as far as it can be worked out without a page.
// Values are never here: the server only tells the names.

/** The secrets of a project in a cluster; those a deployment waits for come first. */
export const secretsOf = (cluster, projectID) => (cluster?.secrets || []).filter((x) => x.project_id === projectID)
  .sort((a, b) => Number(!!b.missing) - Number(!!a.missing) || a.name.localeCompare(b.name));

/** The names a deployment was refused for. */
export const missingSecrets = (cluster, projectID) => secretsOf(cluster, projectID).filter((x) => x.missing).map((x) => x.name);

/** The services of the project in the cluster that get the secret: all, unless they list some. */
export const secretUsers = (cluster, projectID, name) => (cluster?.services || [])
  .filter((v) => v.project_id === projectID && (!v.spec.secrets || v.spec.secrets.includes(name))).map((v) => v.name);

/** Projects with secrets in the cluster that run nothing there. */
export const secretsOnly = (cluster) => [...new Set((cluster?.secrets || []).map((x) => x.project_id))]
  .filter((id) => !(cluster.services || []).some((v) => v.project_id === id));

/** Why `name` cannot be the name of a secret, or ''. */
export function secretNameProblem(name) {
  if (!name) return 'Give it the name the app reads it by.';
  if (name.length > 128 || !/^[A-Za-z_][A-Za-z0-9_]*$/.test(name)) return 'The name of an environment variable such as STRIPE_KEY: letters, digits and underscores.';
  if (['PORT', 'HOST', 'STATE_DIRECTORY'].includes(name) || name.startsWith('GALACTUS_')) return `${name} is set by Galactus. Choose another name.`;
  return '';
}

/** What was typed or pasted as a value. Around a single line, spaces and line breaks are an accident; several lines stay as they are. */
export const secretValue = (text) => (String(text).trim().includes('\n') ? String(text) : String(text).trim());

/** One line about the secrets of a project in a cluster. */
export function secretsLine(cluster, projectID) {
  const all = secretsOf(cluster, projectID);
  const missing = missingSecrets(cluster, projectID);
  if (missing.length) return `Needs a value: ${missing.join(', ')}`;
  return all.length ? `${all.length === 1 ? '1 secret' : `${all.length} secrets`}: ${all.map((x) => x.name).join(', ')}` : 'No secrets';
}
