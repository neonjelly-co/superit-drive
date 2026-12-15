# Require agreement for project admin privileges

The independent Superit gateway and Drive can reload the same member directory at different times. For new signed-in member requests, grant project admin privileges only if both the trusted gateway role and Drive's local role are `admin`. This lets ordinary work continue during a promotion or demotion without requiring every request to match a global directory revision.

## Target integration

Keep the existing checks for `Drive-Secret`, `Remote-User-Id` and local membership. Require exactly one `Remote-Role` supplied by the trusted proxy, with value `admin` or `member`. Reject missing, duplicate and invalid roles. When valid roles differ, use `member` for this request only. Preserve explicit file and folder permissions and leave the directory unchanged.

Guest and public link requests have their own rules. Ongoing transfer checks and Office callbacks continue to consult local permissions independently. The initial header check cannot guarantee that those paths observe changes before Drive reloads its directory.
