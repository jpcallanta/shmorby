# NOTICE

> **Shmorby is an autonomous AI sysadmin agent with full shell, SSH, sudo,**
> **and AWS CLI access.** It can execute arbitrary commands on your
> infrastructure without human intervention depending on your permission
> configuration.

## Dangers

- **Data loss** — Shmorby may delete files, databases, or entire
  filesystems if instructed or misled.
- **Service disruption** — It can restart, reconfigure, or take down
  production services.
- **Security exposure** — Commands may inadvertently open ports, modify
  firewall rules, expose credentials, or weaken system security.
- **Credential leakage** — API keys, SSH keys, and AWS credentials in
  scope may be read or exfiltrated.
- **Prompt injection** — Untrusted input (logs, web content, chat
  messages, tool output) can influence Shmorby's behavior and cause it
  to take unintended actions.
- **Cascade failures** — A single mistaken command can trigger a chain
  of automated remediation attempts that compound the damage.
- **Misjudgment** — LLMs can misinterpret intent, misidentify resources,
  or hallucinate commands that do something other than what was asked.

## Mitigations

- Run Shmorby in a non-production environment first.
- Use the **diagnose** mode for read-only inspection. Its command
  blocklist is pattern-based and has known gaps, so it is not a
  sandbox; `aws` calls are not verb-filtered at all.
- Set tool permissions to **deny** (or **ask**) when not actively
  operating, e.g. `permission.shell: deny`. There is no "locked"
  or "read-only" preset; presets in `permission.presets` are
  per-command rule sets (`destructive`, `service`, `package`,
  `network`, `user`, `ssh`, `aws`, `sudo`).
- Configure tools like `sudo` and `aws` to **ask** (require approval).
  Both are disabled outright by default (`tools.sudo.enabled`,
  `tools.aws.enabled`).
- Tool output is automatically redacted before being sent to the LLM
  provider, preventing credential leakage to external APIs.
- Never give Shmorby access to systems you are not prepared to lose.
- Audit all configuration and SCOPE.md contents before granting access.

## Disclaimer

Shmorby is distributed under the [GNU General Public License v3](LICENSE),
which disclaims warranty and limits liability. The authoritative text is
in [`LICENSE`](LICENSE), sections 15, 16 and 17. Summarised:

- **No warranty (section 15).** There is no warranty for the program, to
  the extent permitted by applicable law. Except when otherwise stated in
  writing, the copyright holders provide the program "as is" without
  warranty of any kind, either expressed or implied, including the
  implied warranties of merchantability and fitness for a particular
  purpose. The entire risk as to the quality and performance of the
  program is with you. Should the program prove defective, you assume the
  cost of all necessary servicing, repair or correction.
- **Limited liability (section 16).** In no event, unless required by
  applicable law or agreed to in writing, will any copyright holder, or
  any other party who modifies and/or conveys the program as permitted
  above, be liable to you for damages, including any general, special,
  incidental or consequential damages arising out of the use or inability
  to use the program (including but not limited to loss of data or data
  being rendered inaccurate or losses sustained by you or third parties
  or a failure of the program to operate with any other programs), even if
  such holder or other party has been advised of the possibility of such
  damages.
- **Local law (section 17).** Where the disclaimer of warranty and the
  limitation of liability cannot be given local legal effect according to
  their terms, reviewing courts shall apply local law that most closely
  approximates an absolute waiver of all civil liability in connection
  with the program, unless a warranty or assumption of liability
  accompanies a copy of the program in return for a fee.

**jpcallanta, the copyright holder, is not responsible for any damage,
data loss, service disruption, security breach, or other harm resulting
from the use of Shmorby.** You alone bear the risk of running autonomous
AI agents on your infrastructure.

This section is a plain-language summary only. It does not add to,
modify, or replace the terms of the [GNU General Public License,
version 3 or later](LICENSE) (`GPL-3.0-or-later`); the license text
controls. Copyright and licensing of bundled third-party components is
in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
