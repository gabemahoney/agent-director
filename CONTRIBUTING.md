# Contributing

You do not need access to our private tickets to contribute. You may format
your commit subjects and trailers as you like; this project does not require
other domains to use or parse a commit format.

Our own commits tied to a ticket or issue use `type(b.<id>): imperative description` or
`type(#N): imperative description`, with a bee ID or GitHub issue number as
the scope. Types are `feat`, `fix`, `docs`, `chore`, `test`, `refactor` and
`build`; for example, `fix(#94): preserve unmatched changes`.
Without a ticket or issue, our commits use a plain scope or none.

Release-note grouping is best-effort: recognized scopes get their own groups,
and unmatched subjects appear under "Other changes". See
[Commit subjects](docs/engineering-guide.md#11-commit-subjects) for details.
