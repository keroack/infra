# Security policy

## Report a vulnerability privately

Do not open a public issue or pull request for a suspected vulnerability and do not
include live credentials in a report.

After private vulnerability reporting is enabled for this repository, use GitHub's
**Report a vulnerability** form on the Security tab. Before that is available, email
`code@sebastienkeroack.com` with the subject `keroack/infra security report`.

Include, when possible:

- the affected commit and component;
- reproduction steps or a minimal proof of concept;
- the expected and observed impact; and
- any suggested mitigation.

The maintainer will coordinate validation, remediation, and disclosure with the
reporter. Avoid accessing data that is not yours, disrupting services, or testing
against production systems without prior written authorization.

## Supported versions

Until a release is published, only the current `main` branch is maintained. This
source-visible repository is proprietary and its visibility does not grant a license
to copy, modify, distribute, or deploy it.

## Credential handling

Secrets do not belong in this repository, examples, test fixtures, issues, or build
logs. If a credential is exposed, revoke and replace it first, then remove it from
the working tree and history. Rewriting history is not a substitute for rotation.
