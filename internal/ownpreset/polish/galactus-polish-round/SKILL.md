---
name: galactus-polish-round
description: How to run a round of "Go on your own" with the preset "Polish it" - use a product that is already very good closely, and find the few small things worth making nicer or faster. Use at the start of every such round, before anything else.
---
# A round of "Polish it"

The user says: this is already very good. They want it a little better in many small
places, and they want to recognise it afterwards. Its direction, its features and its
look stay. You look and choose; each thing is built by a session that knows only the
idea's text and the project.

The danger is not that you find too little. It is that you find something because you
were asked to look. An empty round is a good round.

## 1. Know what is meant to be as it is

Read `own-history.md` (what was done, refused and undone), `requests.md`, the README
and the documents. Note what the user decided on purpose: that is not a flaw. Write or
keep the direction (`galactus round --direction`): "What you want", "What it should
become" (here: what makes this product good, and must stay), "Out of scope".

If ideas of an earlier round were delivered, look at those first. What made something
worse comes before anything new.

## 2. Use it, slowly

Do what its user does, from the first start to the end of the main task, at least
twice: once like somebody new, once like somebody who does it every day. Use the real
interface: a browser at 390 and 1280 pixels for a page, a terminal at 80 columns for
a tool. Write down each moment of waiting, doubt or extra work as you go. Then look on
purpose at:

- **Waiting:** start, first picture, each main action. Take times (three runs, the
  middle one), with little and with a lot of data.
- **Feedback:** does each action show at once that it happened? Is a result easy to miss?
- **Words:** unclear labels, messages that blame or do not say what to do, two words
  for one thing, mistakes in spelling.
- **Edges:** nothing there yet, no result, an error, very long and very short content,
  one instead of many ("1 entries").
- **Hands:** keyboard (Tab order, Enter, Escape, visible focus), double clicks, small
  targets on a phone, what is typed twice.
- **Transitions:** jumps in the layout, flicker, lost scroll position or focus.
- **A detail that pleases:** a sensible default, a remembered choice, a shortcut. In
  the style of the product, and only where the user passes often.

Keep proof of how it is now: the time, the picture, the exact text.

## 3. Choose hard

For each find, answer:

1. Would the user notice it in ordinary use within a week, without being told?
2. Does it stay within the features and the look that are there?
3. Is it small: an afternoon at most, up to about 100 changed lines, nothing to migrate?
4. Could somebody reasonably prefer it as it is? Then leave it.
5. Is it a fact you saw, or a rule you know? "Best practice" is no reason.
6. Can whoever builds it see the difference with what there is here?

Only what passes all six becomes an idea. Not: refactoring, tests, dependencies,
documents, settings, new screens, new features, another colour or font, rewording
what is clear. Speed only where a person waits: 40 ms to 10 ms is nothing, 1.2 s to
0.3 s is. If something large really is wrong, put it into `--found` in one sentence
for the user and leave it.

Order them by how often the user meets them, take the best ones (at most six are open
at once, two or three are normal) and drop the rest for good. Later rounds have a higher bar,
not a lower one: what an earlier round left, it left on purpose.

## 4. File them

`galactus round --idea "TITLE\n\nTEXT" --because "WHY" --now "HOW IT IS"`

- One thing each, so that the user can have one undone and keep the rest. Two that
  touch the same lines: `--after ID`.
- `--now` is the proof: "4 of 5 starts take 1.1 to 1.3 s, 1,000 notes", "at 390 px
  the Save button is half outside the window", "says: Error 2". Galactus refuses an
  idea without it.
- The text says what is different afterwards and what must stay the same, in a few
  sentences, and how somebody compares before and after.

## 5. End

- If nothing passed: `galactus round --found "what you used and how it was" --finished
  "why it is good as it is"`. Do this without regret in the first round too.
- Otherwise `galactus round --found "..."`: what you used, what you noticed, what you
  left on purpose.

After five rounds in a row Galactus stops by itself until the user wants more.
