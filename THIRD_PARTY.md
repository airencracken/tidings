# Third-party components

Exact versions of all Go dependencies are in `go.mod` and `go.sum`. The main
runtime dependencies are:

| Component | Use | License |
| --- | --- | --- |
| Comfylib | Tokens, passwords, backups, proxy and service tools, shared pages | AGPL-3.0-or-later |
| Go x/crypto | bcrypt passwords | BSD-3-Clause |
| Go x/net | HTML parsing and cleaning, XML character sets | BSD-3-Clause |
| Readeck go-readability v2 | Full-story extraction | MIT |
| Go x/image | Feed image decoding and resizing | BSD-3-Clause |
| Gofrs flock | Instance and command file locks | BSD-3-Clause |
| Modernc SQLite | SQLite without cgo | BSD-3-Clause; SQLite public domain |
| [GloVe](https://nlp.stanford.edu/projects/glove/) | Word vectors that `internal/topics/net.bin.gz` started from | PDDL 1.0 |
| [Few-NERD](https://ningding97.github.io/fewnerd/) | Marked sentences that trained `internal/names/net.bin.gz` | CC BY-SA 4.0 |
| [CrossNER](https://github.com/zliucr/CrossNER) | The same | MIT |
| [WNUT 2017](https://github.com/leondz/emerging_entities_17) | The same | CC BY 4.0 |
| [FiNERweb](https://huggingface.co/datasets/whoisjones/fiNERweb) | The same | MIT |
| [Common Pile news](https://huggingface.co/datasets/common-pile/news_filtered) | Stories that trained `internal/meaning/net.bin` | CC BY and CC BY-SA |
| [Wikipedia](https://huggingface.co/datasets/wikimedia/wikipedia) | Openings of English articles, the same | CC BY-SA and GFDL |
| [Granite Embedding English R2](https://huggingface.co/ibm-granite/granite-embedding-english-r2) | The model that placed those texts for training; it is not part of Tidings | Apache-2.0 |

Playwright (Apache-2.0) is a development dependency for browser checks, pinned
in `scripts/browser/package-lock.json`. Nothing from it is served to readers.

[Miniflux](https://miniflux.app/) inspired Tidings' article reading, keyboard
navigation, link cleaning and adaptive fetching.

Publisher names and feed addresses belong to their publishers; no affiliation is
implied. Story text remains the publisher's work.
