# Security policy

## Supported versions

Only the latest release is supported. Please check whether a problem still occurs with it before you report it.

## Reporting a vulnerability

Report vulnerabilities privately through GitHub's private vulnerability reporting: open the repository's **Security** tab and choose **Report a vulnerability**. Please do not report security problems in public issues.

A useful report includes the version (`ai-command-gateway version`), your systemd version (`systemctl --version`), the configuration needed to reproduce the problem, and what an attacker can achieve.

## Scope

In scope are the gateway's own checks: authentication, the `Host` header check, request and parameter validation, per-client access to apps and jobs, rate limits, and how settings are handed to systemd.

What a job may access is defined by the app and profile configuration, and that configuration is the operator's responsibility. The gateway passes profiles and properties to systemd without judging them, so an app or profile that grants more access than intended is a configuration issue, not a vulnerability in the gateway.
