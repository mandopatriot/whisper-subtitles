# Security

Please report a vulnerability privately, through GitHub's private
vulnerability reporting: open the repository's **Security** tab and choose
**Report a vulnerability**. Don't open a public issue for it.

Fixes go into the latest release. Every pull request is scanned by CodeQL
(GitHub's default code scanning setup) and by the govulncheck workflow in
`.github/workflows`, and a ruleset on `main` requires both to pass before a
pull request can be merged.
