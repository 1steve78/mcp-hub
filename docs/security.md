# Security & Permission Architecture

This document outlines the core security principles and architectural boundaries governing tool execution within the agent runtime.

## Architectural Separation of Concerns

The execution pipeline enforces a strict separation between what the model knows, what the system permits, and what the user authorizes:

1. **Tool Registry:** Defines the catalog of available tools, their schemas, and their runtime implementations. It answers: *What tools exist?*
2. **Security Policy Engine:** Evaluates a tool invocation request against static rules, workspace boundaries, and operation classifications. It answers: *Is this operation permitted, and under what conditions?*
3. **Approval Manager:** Handles interactive human-in-the-loop (HITL) confirmation workflows when the policy engine flags an operation as requiring explicit consent. It answers: *Has the user authorized this specific action?*

---

## Core Security Concepts

### Authentication vs. Authorization
* **Authentication (AuthN)** verifies identity—confirming *who* is making a request (e.g., verifying a user session or API token).
* **Authorization (AuthZ)** determines permissions—confirming *what* an authenticated entity is allowed to do. In an agent runtime, even when a user is authenticated, the LLM acting on their behalf is treated as an untrusted deputy whose actions must be explicitly authorized against a security policy.

### Allowlist vs. Denylist
* **Denylist:** Blocks known-bad actions while permitting everything else. This is fragile in agentic systems because models can construct novel arguments or use unexpected tools to bypass filters.
* **Allowlist:** Permits only explicitly approved actions and blocks everything else by default. Our policy engine uses an allowlist approach: unknown tools or unmapped operations are immediately rejected.

### Principle of Least Privilege (PoLP)
An agent should only be granted the minimum capabilities necessary to complete its task. By categorizing tools (e.g., separating `Read` from `Write` and `Delete`) and restricting file operations to a specific project workspace, we limit the blast radius of prompt injections or model hallucinations.

### Human-in-the-Loop (HITL) Execution
Autonomous execution carries high risk when operations mutate state or interact with external systems. HITL execution pauses the runtime before side-effecting operations (such as `write_file`) and presents the exact, validated parameters to the user for explicit approval before the Tool Executor runs the code.

### Fail-Open vs. Fail-Closed Security
* **Fail-Open:** If a security check encounters an error, missing configuration, or unknown input, access is granted.
* **Fail-Closed:** Any ambiguity, evaluation error, unrecognized tool, or path resolution failure results in immediate denial. Our runtime strictly enforces fail-closed defaults—if the policy cannot prove an action is safe and within the workspace, it is blocked.