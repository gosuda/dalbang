# X API fixtures

No answer here was recorded from api.x.com: this project has no X developer app or account to record with. Each file was written by hand to the schema that X's OpenAPI document, `https://api.x.com/2/openapi.json` (fetched 2026-12-10), gives for the answer, and to nothing the client under test does.

- `mentions-page.json` is a 200 answer of `GET /2/users/{id}/mentions` (schema `GetUsersMentionsResponse`): two posts, newest first, with `author_id` and `created_at` asked through `post.fields`, the authors through `expansions=author_id` with one author missing from `includes.users`, and `meta` with `newest_id`, `oldest_id` and `result_count`. One post's text carries CR LF, a lone CR and an escape character, which X allows in a post.
- `mentions-malformed.json` is the same answer with a post that has no `id`, which the schema requires of a post that X sends.
