# Working on Gwaihir

Read `SPEC.md` first. It holds the plan, the evidence and the owner's decisions (section 13). Update it, and the status table in `README.md`, when something changes.

## Commands

```sh
go vet ./...
go test -race ./...
CGO_ENABLED=0 go build ./...
```

All three must pass before a commit.

## Decisions to keep

- One static binary and one data folder. No cgo, no other service.
- Agents never touch the database or the network directly. They use `Env` and return an `Output`; dry runs depend on it.
- All outbound HTTP goes through `internal/fetch`. All SQL lives in `internal/store`.
- A dry run never sends anything.
- Speed before decoration: Go-rendered pages, small TypeScript modules only for the dry run editor and the diagram, no front-end framework. Targets P7 to P9 are the budget.
- The AI step has no tools and no default endpoint. Tests use a fake endpoint, never a paid service.
- Phase 0 code lives in `spike/`. It is throwaway: do not import it from the real packages.

## Rules

- Never state a gain that was not measured. Label numbers with how they were taken, and publish results where Huginn does better.
- Do not commit scenarios or fixtures found on the internet without a licence that allows it. Write our own.
- Keep Huginn's copyright notice. Add every linked library to `THIRD_PARTY_NOTICES.md`.
- The repository is public. No secrets, personal data or local machine paths in files or commit messages.
- Never weaken, skip or delete a test to make it pass.
