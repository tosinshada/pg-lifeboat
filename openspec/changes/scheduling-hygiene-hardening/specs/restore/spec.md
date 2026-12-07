# Spec Delta

## MODIFIED Requirements

### Requirement: Restores are streamed and verified
Restore SHALL pass each stored object through decryption, when the set is encrypted, and decompression to the client tool as a stream, without writing it to local disk. It SHALL verify the stored object's size and SHA-256 against the manifest, and SHALL record the database as failed when they do not match or when decryption fails, with an error stating that the restored database must not be trusted.

#### Scenario: Read-only filesystem
- **WHEN** restore runs in a container with a read-only root filesystem
- **THEN** the databases are restored

#### Scenario: Corrupted dump
- **WHEN** a dump object has been altered since backup
- **THEN** that database is recorded as failed with a checksum error

#### Scenario: Encrypted set on a read-only filesystem
- **WHEN** an encrypted set is restored in a container with a read-only root filesystem and a matching identity
- **THEN** the databases are restored

## ADDED Requirements

### Requirement: Encryption is checked before anything is changed
The checks that run before anything on the target changes SHALL include the set's encryption: an encrypted set SHALL be refused when no configured identity matches one of its recipients, and a set with an unknown encryption method SHALL be refused. These refusals SHALL be reported together with every other failed check.

#### Scenario: Missing identity and missing database together
- **WHEN** an encrypted set is restored with no identity and `--databases` names a database that is not in the set
- **THEN** both problems are reported, nothing on the target is changed, and the exit code is 1
