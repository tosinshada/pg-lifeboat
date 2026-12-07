# Spec Delta

## Purpose

Encrypts stored backups with age public keys, so that the bucket and the backup container never hold what is needed to read the data, while listing and retention keep working without a key.

## ADDED Requirements

### Requirement: Backups are encrypted when recipients are configured
When `PGL_ENCRYPTION_RECIPIENTS` is set, every object a backup stores except the manifest (the roles file and every dump) SHALL be encrypted in the age format to every recipient listed. Recipients SHALL be age post-quantum hybrid (ML-KEM-768 + X25519) public keys (`age1pq1…`), as `age-keygen` generates by default, separated by commas. Classic X25519 recipients (`age1…` without `pq`) SHALL be rejected, so that no set is protected only by keys that a quantum computer could break. Encryption SHALL be applied after compression, and the size and SHA-256 recorded in the manifest SHALL be those of the stored, encrypted bytes. When `PGL_ENCRYPTION_RECIPIENTS` is not set, objects SHALL be stored unencrypted. A backup SHALL need no private key.

#### Scenario: Encrypted set
- **WHEN** a backup runs with `PGL_ENCRYPTION_RECIPIENTS` set to one recipient
- **THEN** the roles file and every dump in the set can be decrypted with that recipient's identity by the `age` command-line tool, and the decrypted bytes are a valid zstd stream

#### Scenario: Several recipients
- **WHEN** `PGL_ENCRYPTION_RECIPIENTS` lists two recipients
- **THEN** each stored object can be decrypted with either recipient's identity alone

#### Scenario: Classic recipient rejected
- **WHEN** `PGL_ENCRYPTION_RECIPIENTS` holds a classic X25519 recipient generated with `age-keygen -pq=false`
- **THEN** configuration fails before anything is stored, with an error naming `PGL_ENCRYPTION_RECIPIENTS`, stating that only post-quantum recipients (`age1pq1…`) are accepted, and the exit code is 2

#### Scenario: Not configured
- **WHEN** a backup runs without `PGL_ENCRYPTION_RECIPIENTS`
- **THEN** the stored objects are plain zstd streams

### Requirement: The manifest records the encryption
The manifest SHALL stay unencrypted. For an encrypted set its `encryption` field SHALL be an object with `method` set to `age` and `recipients` listing the recipients the set was encrypted to. For an unencrypted set it SHALL be `null`. Every object in one set SHALL share the set's encryption.

#### Scenario: Encryption recorded
- **WHEN** a backup runs with recipient `age1pq1abc…`
- **THEN** the manifest's `encryption` is `{"method": "age", "recipients": ["age1pq1abc…"]}`

### Requirement: Backup containers do not need the identity
The `backup` and `schedule` commands SHALL NOT use an identity. When `PGL_ENCRYPTION_IDENTITY` or `PGL_ENCRYPTION_IDENTITY_FILE` is set for them, a warning SHALL say that backups need only the recipients and that the identity should not be given to the backup container.

#### Scenario: Identity given to a backup
- **WHEN** `backup` runs with both `PGL_ENCRYPTION_RECIPIENTS` and `PGL_ENCRYPTION_IDENTITY` set
- **THEN** the backup succeeds and a warning about the identity is logged

### Requirement: Restore decrypts with a matching identity
Restore SHALL read identities from `PGL_ENCRYPTION_IDENTITY` or `PGL_ENCRYPTION_IDENTITY_FILE`, in the age identity file format: one or more post-quantum hybrid identities (`AGE-SECRET-KEY-PQ-1…`), one per line, with blank lines and lines starting with `#` ignored. When the set to restore is encrypted, restore SHALL refuse with nothing changed when no identity is configured, or when none of the configured identities belongs to a recipient recorded in the manifest. The refusal SHALL list the recipients the set was encrypted to. An unencrypted set SHALL restore without an identity, and a configured identity SHALL then be ignored.

#### Scenario: Encrypted set restored
- **WHEN** an encrypted set is restored with `PGL_ENCRYPTION_IDENTITY_FILE` naming a file that holds the matching identity
- **THEN** the databases are restored and match the source

#### Scenario: No identity
- **WHEN** an encrypted set is restored without any identity configured
- **THEN** restore refuses before changing anything, names the set's recipients, and the exit code is 1

#### Scenario: Wrong identity
- **WHEN** an encrypted set is restored with an identity whose recipient is not in the manifest
- **THEN** restore refuses before changing anything, names the set's recipients, and the exit code is 1

#### Scenario: One of several identities matches
- **WHEN** the identity file holds two identities and only the second belongs to a recipient of the set
- **THEN** the set is restored

### Requirement: Unknown encryption is refused
Restore SHALL refuse, with nothing changed, a set whose `encryption` names a method other than `age` or is not in the form described above. The refusal SHALL state that the set was written by a newer or different pg-lifeboat.

#### Scenario: Unknown method
- **WHEN** a manifest's `encryption` is `{"method": "other"}`
- **THEN** restore refuses before changing anything and the exit code is 1

### Requirement: Encrypted objects are authenticated on restore
A stored object that fails age decryption or authentication during restore SHALL fail the database it belongs to in the same way as a checksum mismatch. The error SHALL state that the object cannot be trusted. Nothing decrypted from an object SHALL count as restored once its authentication has failed.

#### Scenario: Tampered ciphertext
- **WHEN** one byte of an encrypted dump is changed and the manifest's checksum is updated to match
- **THEN** that database is recorded as failed with a decryption error and the other databases are restored

### Requirement: Listing and retention work without the identity
`list`, `prune`, `check` and retention SHALL work on encrypted sets without any identity, using only the manifests.

#### Scenario: List encrypted sets
- **WHEN** `list` runs with read access to a bucket holding encrypted sets and no identity configured
- **THEN** every set is listed with its status and sizes, and is shown as encrypted
