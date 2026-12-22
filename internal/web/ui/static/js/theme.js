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
  // Presence when nothing was chosen: full on a desktop, subtle on a phone,
  // off on a device that says it is short of memory, cores or data.
  var nav = window.navigator;
  var weak = (nav.deviceMemory && nav.deviceMemory <= 2) || (nav.hardwareConcurrency && nav.hardwareConcurrency <= 2) ||
    (nav.connection && nav.connection.saveData === true);
  var auto = weak ? 'off' : window.matchMedia('(max-width: 899px)').matches ? 'subtle' : 'full';
  root.dataset.presenceAuto = auto;
  root.dataset.presence = presence === 'full' || presence === 'subtle' || presence === 'off' ? presence : auto;
})();
