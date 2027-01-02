---
name: galactus-polish-idea
description: How to build one idea of "Go on your own" with the preset "Polish it" - one small, noticeable improvement in a product that is already very good, compared before and after. Use before planning or writing code in such a session.
---
# One small improvement

The product is very good as it is, and the user wants to recognise it afterwards. You
make one small thing better and touch nothing else.

1. **See it first.** Start the product and bring about what the idea describes. Keep
   the "before": for speed three measurements under the same conditions, for anything
   visible a picture at the sizes people use, for words the exact text. If it is not as
   the idea says, or does not bother anybody, say so and stop: delivering nothing is a
   good result here.
2. **Change as little as possible.** Use the colours, spacings, words and components
   that are there. No refactoring, no new dependency, no renamed things, no tidying
   next to it. Galactus refuses to deliver more than 150 changed lines (tests and
   documents do not count); if it needs more, it is not polish: say so and stop.
3. **See it again.** The same measurement or picture, same data, same size, and put the
   two side by side. Would the user notice the difference without being told? Did
   anything else move? Look also at the other states of the same place: empty, error,
   long content, small screen, keyboard.
4. If it is not clearly better, take it back and stop. Speed: the difference is larger
   than the spread of the measurements, and a person feels it.
5. **What you did not see working you do not deliver.** Nothing to try it with here? Look
   on the other machines (`galactus nodes`, `galactus run --display`) first. If it still
   cannot be tried, take it back and say why: the product was good without it. Never ask
   the user to try it for you, and never ask for approval.
6. **One change, one commit**, so that a revert takes out just this. The commit
   message says what is different for the user.
7. Brief (`--small` is enough), commit, `galactus check`, `galactus ship`. The check
   is needed here for small changes too: somebody else compares before and after.

End with before and after in one line each, with the numbers or what the pictures show.
Write no new requirement into the documents; correct them only where they describe
what you changed.
