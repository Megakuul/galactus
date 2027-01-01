// What the console calls itself and everything in it. The owner found
// Galactus too serious and wanted every big word to say this instead.

export const NAME = 'Barack Obama';

/** The title of the browser tab: the name first, unless it is about a thing
 *  the user named (a project, a session), which tells open tabs apart. */
export const windowTitle = (what, { named = false } = {}) => (!what ? NAME : named ? `${what} · ${NAME}` : `${NAME} · ${what}`);
