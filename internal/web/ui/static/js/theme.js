// Applies the saved appearance before the first paint, so a light-theme user
// never sees a dark flash and the backdrop starts at its chosen level. Loaded
// as a classic, render-blocking script; the rest of the app is deferred
// modules. Keep it tiny.
(function () {
  var theme = 'system';
  var density = 'comfortable';
  var presence = null;
  try {
    theme = JSON.parse(localStorage.getItem('galactus.theme') || '"system"');
    density = JSON.parse(localStorage.getItem('galactus.density') || '"comfortable"');
    presence = JSON.parse(localStorage.getItem('galactus.presence') || 'null');
  } catch (e) { /* private mode or damaged value: defaults */ }
  var root = document.documentElement;
  var dark = theme === 'dark' || (theme !== 'light' && window.matchMedia('(prefers-color-scheme: dark)').matches);
  root.dataset.theme = dark ? 'dark' : 'light';
  root.dataset.density = density;
  // The large photographs when nothing was chosen: shown, unless the browser
  // is to save data.
  var nav = window.navigator;
  var auto = nav.connection && nav.connection.saveData === true ? 'off' : 'full';
  root.dataset.presenceAuto = auto;
  root.dataset.presence = presence === 'full' || presence === 'subtle' || presence === 'off' ? presence : auto;
})();
