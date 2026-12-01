keywords.json, refs.json, document.json and drift.json are written by hand for this library.

The files here and under ../schematexts are indented by two spaces, except a deeply nested schema (the 512 and 513 level cases) and the chain of 300 `$ref` hops in refs.json, whose "schema" value is written as compact JSON on one line. A reader of these files must allow a JSON depth of at least 515.

The suite_*.json files are converted from the JSON Schema Test Suite (draft 2020-12 cases, validation/tests) at commit e2a68a15cd490750fd6b95e604e4054d7d978d1f. Only the groups whose schemas use the checked keywords are kept; the problems lists of the invalid cases are this check's own answers.

The JSON Schema Test Suite is under the MIT licence, copyright (c) 2012 Julian Berman; the full text is in LICENSE-JSON-Schema-Test-Suite.
