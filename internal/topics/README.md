# The topics net

`net.bin.gz` says which of the 49 topics in `topics.txt` a story is about. It
has one table of 65,536 rows and one small layer, and runs in plain Go. Rules
around it skip stories with almost no words and tell matches from video games.

It started from [GloVe](https://nlp.stanford.edu/projects/glove/) word vectors
(6B, 50 numbers a word; Pennington et al., 2014, PDDL 1.0). `scripts/topics`
then trained it on 16,000 stories from the public feeds in Tidings' source
directory, read once in December 2026 and marked by
[deberta-v3-large-zeroshot-v2.0-c](https://huggingface.co/MoritzLaurer/deberta-v3-large-zeroshot-v2.0-c),
MIT. The stories are not part of this repository.

No member's reading was used to train it.

On 478 stories it was not trained on, 57% get a topic, and the first one is
among those that Gemma 4 26B chose 90% of the time. For sources it had never
seen, that is 49% and 93%, on 145 stories.

## Training it again

Corrections downloaded from **Review names and topics** go last:

    go run ./scripts/topics -stories stories.json -marks labels.jsonl -test exam.jsonl \
        -vectors 50d.txt -write internal/topics/net.bin.gz tidings-topics.jsonl

Add `-unseen` to test on sources left out of training. Raise `Version` with
every new net, so that Tidings goes over its stories again.
