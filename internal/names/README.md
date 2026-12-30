# The names net

`net.bin.gz` finds people, organizations, places and things in stories. It has
one table of 65,536 rows and two small layers, and runs in plain Go.

It was trained by `scripts/names` on two sets of sentences:

- [Few-NERD](https://ningding97.github.io/fewnerd/), sentences from Wikipedia
  marked by people. Ding et al., 2021, CC BY-SA 4.0.
- Sentences from the public feeds in Tidings' source directory, read once in
  December 2026 and marked by
  [GLiNER large v2.1](https://huggingface.co/urchade/gliner_large-v2.1),
  Apache 2.0. The sentences are not part of this repository.

No member's reading was used to train it.
