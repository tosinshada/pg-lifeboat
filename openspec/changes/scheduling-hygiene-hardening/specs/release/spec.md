# Spec Delta

## Purpose

Publishes tested, versioned, multi-architecture container images and a matching GitHub release whenever a version tag is pushed, so users can run a released image instead of building their own.

## ADDED Requirements

### Requirement: A version tag triggers a release
Pushing a git tag of the form `vX.Y.Z`, optionally followed by a pre-release suffix such as `-rc.1`, SHALL start the release. Other tags and branch pushes SHALL NOT publish anything.

#### Scenario: Stable tag
- **WHEN** the tag `v0.1.0` is pushed
- **THEN** the release starts

#### Scenario: Other tag
- **WHEN** the tag `nightly` is pushed
- **THEN** nothing is published

### Requirement: Nothing is published unless the checks pass
Before publishing, the release SHALL run lint, the unit tests and the image smoke test for the tagged commit. When any of them fails, no image and no GitHub release SHALL be published.

#### Scenario: Failing unit test
- **WHEN** a unit test fails on the tagged commit
- **THEN** no image is pushed and no GitHub release is created

### Requirement: The image is published for both platforms with version tags
The release SHALL push one multi-platform image for `linux/amd64` and `linux/arm64` to `ghcr.io/<owner>/pg-lifeboat`. A stable version `X.Y.Z` SHALL be tagged `X.Y.Z`, `X.Y`, `X` and `latest`. A pre-release SHALL be tagged only with its full version and SHALL NOT move `X.Y`, `X` or `latest`. The published image SHALL carry a build provenance attestation and an SBOM. The binary in the image SHALL report the version without the leading `v`, and the tagged commit.

#### Scenario: Stable image tags
- **WHEN** `v1.2.3` is released
- **THEN** `ghcr.io/<owner>/pg-lifeboat:1.2.3`, `:1.2`, `:1` and `:latest` all name the same image, for both platforms

#### Scenario: Pre-release image tags
- **WHEN** `v1.3.0-rc.1` is released
- **THEN** only `:1.3.0-rc.1` is created and `:latest` still names `1.2.3`

#### Scenario: Version reported
- **WHEN** `docker run ghcr.io/<owner>/pg-lifeboat:1.2.3 version` runs
- **THEN** the output contains `1.2.3` and the tagged commit

### Requirement: A GitHub release is created
After the image is published, the release SHALL create a GitHub release for the tag, with notes generated from the changes since the previous release and the image reference with its digest. A pre-release tag SHALL create a release marked as a pre-release.

#### Scenario: Release notes
- **WHEN** `v0.1.0` is released
- **THEN** a GitHub release named `v0.1.0` exists and its notes include `ghcr.io/<owner>/pg-lifeboat:0.1.0` and the image digest
