# The names net

`net.bin.gz` finds people, organizations, places and things in stories. It has
one table of 65,536 rows and two small layers, and runs in plain Go.

It was trained by `scripts/names` on these sentences:

- [Few-NERD](https://ningding97.github.io/fewnerd/), sentences from Wikipedia
  marked by people. Ding et al., 2021, CC BY-SA 4.0.
- [CrossNER](https://github.com/zliucr/CrossNER), without its news part. Liu et
  al., 2020, MIT.
- [WNUT 2017](https://github.com/leondz/emerging_entities_17), posts and comments.
  Derczynski et al., 2017, CC BY 4.0.
- [FiNERweb](https://huggingface.co/datasets/whoisjones/fiNERweb), its English
  part, MIT.
- Sentences from the public feeds in Tidings' source directory, read once in
  December 2026 and marked by
  [GLiNER large v2.1](https://huggingface.co/urchade/gliner_large-v2.1),
  Apache 2.0. The sentences are not part of this repository.

No member's reading was used to train it.

On Stanford's hand-marked
[Worldwide English Newswire](https://github.com/stanfordnlp/en-worldwide-newswire),
which it was not trained on, 77% of 38,000 mentions come out exactly right.
