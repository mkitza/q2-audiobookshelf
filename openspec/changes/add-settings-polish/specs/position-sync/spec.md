# Spec Delta

## ADDED Requirements

### Requirement: Sync Progress switch
Settings' Sync Progress row (On by default) SHALL control whether listening updates the server.
When Off, the app SHALL send no position PATCH and no batch flush — and the local record SHALL
continue, so Continue still works and nothing is lost; downloads SHALL be unaffected. Turning On
again SHALL resume write-backs from the local record.

#### Scenario: Sync off silences the server
- **WHEN** the user listens with Sync Progress Off
- **THEN** the server's progress for that book does not change, and downloads continue to work

#### Scenario: Local record survives sync-off listening
- **WHEN** the user listens offline-mannered with Sync Progress Off and turns it On later
- **THEN** the next write-back carries the position from the local record kept during the Off period
