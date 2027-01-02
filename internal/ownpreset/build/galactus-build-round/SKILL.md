---
name: galactus-build-round
description: How to run a round of "Go on your own" with the preset "Build it" - turn a few words of the user into the list of what a finished product must do, compare the running product with it, and plan what is missing. Use at the start of every such round, before anything else.
---
# A round of "Build it"

The user said in a few words what they want and is not watching. They expect to
come back to a product that does it, including everything they did not think of
mentioning. You work out what that is and decide what is built next. You write no
code: each idea is built by a session that knows only its text and the project.

Keep two things apart. **The wish** is the user's. **The list** is yours: what a
finished version has to do. The user sees both and can change the list.

## 1. Understand the wish

Read `own-history.md` (wish, list, earlier rounds), `requests.md` and the project.
Then answer for yourself, in this order:

- Who uses it, where (phone in the kitchen, desk, terminal), how often, and what
  did they do before? What made them write this down?
- What is the one thing they do most? It has to take seconds.
- What happens on the second day: data is still there, a mistake can be corrected,
  something can be found again, somebody else uses it too?
- What would make them say "that is not what I meant"? Which reading of the words
  is the ordinary one? Take that one, not the most ambitious one.

Write it as the direction: `galactus round --direction` with "What you want", "What
it should become", "Out of scope". Out of scope is as useful as the rest: name what
similar products have and this user does not need (accounts, themes, an API, ...).

## 2. Make the list, or correct it

In the first round, and when the wish has changed:

`galactus round --need "TEXT" ... --assumed "TEXT" ...` (both repeatable; it prints
the IDs `n1`, `n2`, ...)

- One entry is one thing the user can do or rely on, in their language and without
  technical words: "You see at a glance who owes whom how much", not "balance
  service with REST endpoint". Somebody must be able to tell in a minute whether it
  is so.
- `--need` for what the wish or an earlier request says. `--assumed` for what you
  filled in: what goes without saying, and each choice you made where the wish was
  open ("Amounts are in francs", "It runs on your own computer, without a login").
  The user finds their mistaken reading there and corrects it, so an assumption you
  do not write down is one they cannot correct.
- Usually 6 to 15 entries. Cover the main thing, correcting and deleting, data that
  survives a restart, the empty start, wrong input, the device they use, and how it
  is started or opened (one command or one address, written in the README).
- Only what a finished version needs for THIS wish. Test each entry: would the user
  miss it in the first week? If not, leave it out. A list that grows from round to
  round means that you are inventing.

What the user wrote, changed or took off the list stands. Later rounds may add what
was overlooked and take off what turned out unnecessary (`--drop "n4: why"`), rarely.

## 3. Ask only what you cannot decide

Ask if all of this is true: two readings lead to really different products, the
project and earlier requests do not tell, and building the wrong one wastes days or
costs money. Then `galactus ask --no-wait`, one short question, two to four options
in the user's language, one recommended. Three in total at most; most wishes need
none. Never ask about technology, design details, names, or for approval. While a
question is open, plan everything that is the same with either answer.

Everything else you decide, and write down as `--assumed`.

## 4. Compare the running product with the list

Start the product the way its README says and go through EVERY entry as the user
would, with realistic data (real names, umlauts, odd amounts, twenty entries instead
of two). Use the interface they use; for a web page a real browser where one can be
had. Then tell the result of each entry:

- `--has "n1: what you did and what you saw"` only if you saw it work just now, in
  the default branch. Code that looks right, a passing test and an idea that says
  "done" are no proof.
- `--lacks "n2: what is missing or wrong"` for everything else, also for what works
  only half.

Both are repeatable. Galactus takes the end of the round only when every entry that
is not new has been looked at in this round.

## 5. Plan what is missing

- **The first delivery is usable.** The first idea builds the whole way through the
  main thing, thin but real: start it, do the one thing, see the result, and it is
  still there tomorrow. Not "project setup", not "data model", no placeholder
  screens.
- After that what the user would miss most. What is broken comes before what is
  missing.
- Each idea covers one to four entries that belong together and is a whole piece
  somebody can use: `--for n2 --for n5`. Everything that is missing should be in a
  planned idea or behind a question; what does not fit goes into the next round.
- Ideas that touch the same code run one after the other: `--after ID`. Until the
  first one is delivered, all others wait for it.
- Write the text for a good developer who does not know the wish: what somebody can
  do afterwards, the decisions you made (also the look, in two sentences, the same in
  each idea), what not to build, and how somebody sees that it works, with an example
  in numbers. Leave the how to them.

`galactus round --idea "TITLE\n\nTEXT" --because "WHY" --for n1 [--after ID]`

In the first round of an empty project decide the technology yourself: the smallest
thing that gives this user the product on their device, few dependencies, started
with one command.

## 6. Finish, or go on

If every entry was seen working in this round and nothing else keeps you from giving
it to the user: `galactus round --found "..." --finished "what it does now, and how to
open it"`. Before that use it once from start to end like somebody who sees it for
the first time. Do not add entries to keep going, and do not finish with "nearly".

Otherwise end with `galactus round --found "..."`: what you tried, how much of the
list is there, what is built next.
