// The menu bar icon of `galactus-node tray` (tray_darwin.go), run by
// osascript. Arguments: the file with what to show, the process that writes
// it, and the title of the last entry. The icon goes when the process does.
ObjC.import('Cocoa');
ObjC.import('signal');

function run(argv) {
  const file = argv[0];
  const parent = Number(argv[1]);
  const app = $.NSApplication.sharedApplication;
  app.setActivationPolicy($.NSApplicationActivationPolicyAccessory);
  const item = $.NSStatusBar.systemStatusBar.statusItemWithLength($.NSVariableStatusItemLength);
  let last = '';
  let url = '';

  const draw = () => {
    const text = $.NSString.stringWithContentsOfFileEncodingError(file, $.NSUTF8StringEncoding, null);
    if (text.isNil() || text.js === last) return;
    last = text.js;
    const view = JSON.parse(last);
    url = view.url;
    const data = $.NSData.alloc.initWithBase64EncodedStringOptions(view.icon, 0);
    const image = $.NSImage.alloc.initWithData(data);
    image.setSize($.NSMakeSize(18, 18));
    image.setTemplate(true);
    item.button.setImage(image);
    item.button.setToolTip(view.lines[0]);
    const menu = $.NSMenu.alloc.init;
    menu.setAutoenablesItems(false);
    const add = (title, action) => {
      const entry = $.NSMenuItem.alloc.initWithTitleActionKeyEquivalent(title, action, '');
      if (action) entry.setTarget(target);
      entry.setEnabled(!!action);
      menu.addItem(entry);
    };
    view.lines.forEach((line) => add(line, null));
    menu.addItem($.NSMenuItem.separatorItem);
    if (url) add('Open Galactus', 'open:');
    add(argv[2], 'quit:');
    item.setMenu(menu);
  };

  ObjC.registerSubclass({
    name: 'GalactusTray',
    methods: {
      'open:': { types: ['void', ['id']], implementation: () => { $.NSWorkspace.sharedWorkspace.openURL($.NSURL.URLWithString(url)); } },
      'quit:': { types: ['void', ['id']], implementation: () => { app.terminate(null); } },
      'tick:': { types: ['void', ['id']], implementation: () => { if ($.kill(parent, 0) !== 0) app.terminate(null); draw(); } },
    },
  });
  const target = $.GalactusTray.alloc.init;
  draw();
  $.NSTimer.scheduledTimerWithTimeIntervalTargetSelectorUserInfoRepeats(2, target, 'tick:', null, true);
  app.run;
}
