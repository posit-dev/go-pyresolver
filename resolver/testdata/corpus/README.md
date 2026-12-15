# Frozen PyPI corpus

Realistic requirement sets, solved offline by `TestCorpus`
(`resolver/corpus_test.go`) over recorded PyPI metadata. Each set has pins
checked against `golden.txt` and budgets for index fetches, solver decisions and
backtracks. Tracks rstudio/package-manager#23397.

## Cutoff

One cutoff for every set: `2026-12-01T00:00:00Z`, stored in each fixture as
`exclude_newer`. It is after python-dateutil 3.0.0 (2026-10-21) and 4.0.0
(2026-11-01), the releases the #23391 boto3 walk-down needs. A file uploaded
after the cutoff does not exist for the replay. Python is 3.13.5, on linux
x86_64 with glibc 2.28 wheel tags (Home Assistant needs 3.13).

## Sets

`requirements.in` in each directory holds the root requirements. They were
written for this repo from the names in the issue, not copied from any other
project. The #22613 `s3fs` + `anndata` shape, the `pandas-boto3`,
`boto3-urllib3`, `starlette-fastapi` and `numpy-numba` shapes are the boto3 and
backtracking family; `apache-airflow`, `jupyter`, `homeassistant` and
`transformers-torch` are the large ones.

`golden.txt` is go-pyresolver's own answer when the set was recorded, not uv's.
It guards against drift; it does not say the answer is what pip or uv would pick.

## Files

- `requirements.in`: the roots.
- `golden.txt`: `name==version` per pin.
- `fixture.json.gz`: gzipped JSON, the same closure format as
  `testdata/ecosystem` plus `exclude_newer`.

## Re-record

```sh
GPR_CORPUS_GEN=1 go test ./resolver/ -run TestGenerateCorpusFixtures -v -timeout 60m
```

`GPR_CORPUS_SETS=boto3,jupyter` limits it to some sets. The recorder is the
ecosystem recorder (`resolver/ecosystem_gen_test.go`) run with the same options
the replay uses (`corpusOptions`), so the fixture holds what the resolver asks.
Change the cutoff only in `corpusExcludeNewer`, then re-record every set and
update the budgets in `corpusSets`.

Replay needs no network and no env var. It fails with "fixture lacks ..." if
the resolver asks for something the recording lacks.

## Budgets

Each budget is `measured + max(1, ceil(measured / 10))`. The solve is
deterministic offline (identical counters over three runs), so the headroom is
small. A set over budget fails with its name, the counter, measured and budget.

## License

Fixtures are PyPI public metadata (names, versions, wheel tags, `Requires-Dist`
lines), fetched read-only by this repo's recorder.
