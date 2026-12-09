# Migrations

goose migrations, built into the server and applied at every start (SPEC §14.2).

- Files are numbered SQL files, `00001_<what>.sql`, each with a `-- +goose Up` section and no Down
  section: migrations go forward only, and a mistake is fixed by a new migration.
- **A released migration is never edited, renamed or deleted.** goose remembers which numbers it
  applied, not their contents: an edit would silently skip production while every fresh database got
  it. CI checks that the migrations present at the last software release are unchanged.
- Every schema change is reviewed before it is written (the user reviews the data model).
