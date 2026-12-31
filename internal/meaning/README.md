# The meaning net

`net.bin` places a story or a short phrase by what it is about, as 128 numbers.
A phrase lies near the stories on it even when they share no words. It is one
table of rows for words and pieces of words, and runs in plain Go.

It was trained to give nearly the same places as a much larger model, IBM's
[Granite Embedding English R2](https://huggingface.co/ibm-granite/granite-embedding-english-r2)
(Apache 2.0, revision 47ea694b), on these texts:

- 108,667 stories from [Common Pile news](https://huggingface.co/datasets/common-pile/news_filtered),
  CC BY and CC BY-SA.
- The openings of 340,324 articles in English
  [Wikipedia](https://huggingface.co/datasets/wikimedia/wikipedia) (20231101.en),
  CC BY-SA and GFDL.
- 8,539 stories from the public feeds in Tidings' source directory, read once in
  December 2026. They belong to their publishers and are not part of this
  repository.

No member's reading was used to train it, or to choose how it is used.

## How it is used

**Worth a look** adds it to the word rules in `internal/reader/look.go`. How the
two are mixed was settled on 42 phrases and 7,609 of those public stories,
answered for that purpose. Of what the mix showed first, 88% was on the subject,
next to 76% for the rules alone.

It reads English only, and it judges very short stories mostly by their words.

## Replacing it

    go run ./scripts/meaning trained.bin internal/meaning/net.bin

A new net needs new cutoffs in `internal/reader/look.go`, because closeness means
something else in each net. `TestSensesMatchTheTrainedNet` holds values from the
program that trained it.
