# Changelog

## v0.1.37-alpha

### Changes by default

Background reflection no longer wakes the parent conversation or delays its goals. When a review needs multiple slices, the reflector continues automatically up to the original history boundary. The default trigger remains 25 completed turns. No configuration or database migration is required.

### Fixed

- Keep reflection completion notices out of the parent conversation. Other subagent notifications are unchanged.
- Preserve failure status and retry backoff when a background review cannot finish.
