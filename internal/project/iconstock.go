package project

import (
	"path"
	"strings"
)

// Icons that belong to a framework, not to the project: what a generator
// writes into every new project. Showing one would make several projects look
// alike and hide a logo that is really theirs, so they come last.

// stockNames are file names no project gives to its own icon.
var stockNames = map[string]bool{
	"vite.svg": true, "react.svg": true, "vue.svg": true, "svelte.svg": true, "solid.svg": true, "preact.svg": true,
	"lit.svg": true, "qwik.svg": true, "next.svg": true, "vercel.svg": true, "tauri.svg": true, "astro.svg": true,
	"typescript.svg": true, "javascript.svg": true, "svelte-logo.svg": true, "react-logo.png": true,
	"react-logo@2x.png": true, "react-logo@3x.png": true, "partial-react-logo.png": true, "docusaurus.png": true,
}

// stockBlobs are the Git object IDs (SHA-1) of the ones with an ordinary
// name. A repository with SHA-256 objects does without the list.
var stockBlobs = map[string]bool{
	"718d6fea4835ec2d246af9800eddb7ffb276240c": true, // create-next-app, favicon.ico
	"af98450595e8b8efd9e505cddc5ed705b665a4d8": true, // create-next-app 16, favicon.ico
	"6893eb13237060adc0c968a690149a49faa2d7d3": true, // create-vite 9, favicon.svg
	"0906f9ca5ea46fa7481d645fa1fd380cba0428ad": true, // create-vite 9 vanilla, favicon.svg
	"a11777cc471a4344702741ab1c8a588998b1311a": true, // create-react-app, favicon.ico
	"fc44b0a3796c0e0a64c3d858ca038bd4570465d9": true, // create-react-app, logo192.png
	"a4e47a6545bc15971f8f63fba70e4013df88a664": true, // create-react-app, logo512.png
	"9dfc1c058cebbef8b891c5062be6f31033d7d186": true, // create-react-app, logo.svg
	"df36fcfb72584e00488330b560ebcf34a41c64c2": true, // create-vue, favicon.ico
	"7565660356e5b3723c9c33d508b830c9cfbea29f": true, // create-vue, logo.svg
	"cc5dc66a3a524f4167cc097452cbe3c3883a684c": true, // sv, favicon.svg
	"825b9e65af7c104cfb07089bb28659393b4f2097": true, // create-svelte, favicon.png
	"57614f9c967596fad0a3989bec2b1deff33034f6": true, // Angular, favicon.ico
	"c01d54bcd39a5f853428f3cd5aa0f383d963c484": true, // Docusaurus, favicon.ico
	"9db6d0d066e3df092350a71e4c4ec5a90190b7c3": true, // Docusaurus, logo.svg
	"7165a53c7475d846df195bc570482459d61bad67": true, // Expo, icon.png
	"67c777a454236bef606387cbcfade762c0d3190a": true, // Expo, icon.png
	"a0b1526fc7b78680fd8d733dbc6113e1af695487": true, // Expo 52, icon.png
	"408bd746615785760b09e6f23fa8378d3e614331": true, // Expo, favicon.png
	"e75f697b1801871ad8cd9309b05e8ffe8c6b6d01": true, // Expo 52, favicon.png
	"4a537e155f0bea798078e0f3cc016f3e5234301d": true, // Tauri, 128x128@2x.png
	"8b1c4652eff420f6f676c21a909e7e364f040184": true, // Tauri, icon.png
	"06c23c82fea615c9394c4c7f487392e3f0a2fd4a": true, // Tauri, icon.ico
	"9c0ad672d8ce5a6ac754d560368c332ce87add2a": true, // Tauri, 32x32.png
	"24045aa194652c0d20a39b178c7a303968ea5064": true, // Tauri, 128x128.png
	"17987b79bb8a35cc66c3c1fd44f5a5526c1b78be": true, // Flutter, ic_launcher.png, mdpi
	"db77bb4b7b0906d62b1847e87f15cdcacf6a4f29": true, // Flutter, ic_launcher.png, hdpi
	"09d4391482be68e9e4a07fab769b5de337d16eb1": true, // Flutter, ic_launcher.png, xhdpi
	"d5f1c8d34e7a88e3f88bea192c3a370d44689c3c": true, // Flutter, ic_launcher.png, xxhdpi
	"4d6372eebdb28e45604e46eeda8dd24651419bc0": true, // Flutter, ic_launcher.png, xxxhdpi
}

func stockIcon(f iconFile) bool {
	return f.data == nil && (stockBlobs[f.sha] || stockNames[strings.ToLower(path.Base(f.path))])
}
