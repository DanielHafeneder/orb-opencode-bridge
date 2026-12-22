# Meta Muse Spark + OpenCode: Multi-Model Delegation Strategy

## 1. The overall idea

This could become a very interesting architecture. You're essentially
building a **multi-model AI system where OpenCode is the central
orchestrator and Meta Muse is an additional intelligence resource that
you can delegate work to.**

The most important principle:

**Don't use Muse as another coding agent. Use it as a specialist that
takes work away from your expensive or limited coding models.**

Your OpenCode models should spend their tokens on tasks that require
repository access, tool execution, debugging and implementation. Muse
should handle tasks that can be completed independently, especially
reasoning, analysis, research, planning and critique.

There is an important distinction to establish first: the exact Meta
product and model behind the WhatsApp experience.

## 2. Which Meta model is available in WhatsApp?

There are two related but different things in Meta's ecosystem:

-   **Meta AI in WhatsApp:** The familiar AI assistant, generally
    accessed through the blue Meta AI circle or an AI chat. Meta
    announced that Muse Spark would power Meta AI and began rolling it
    out to WhatsApp in May 2026.
-   **Muse, the personal AI agent:** A newer, more agentic product, with
    its own persistent workspace and additional capabilities. Meta has
    been expanding its availability, including to the EU in December
    2026.

The underlying model family includes Muse Spark, but the product and the
model are not interchangeable concepts.

For Germany specifically, Meta confirmed on December 7 that Muse is
available on WhatsApp, iOS, Android and muse.ai, and that it is powered
by Muse Spark. So if you're using the new personal Muse agent, rather
than the old Meta AI assistant, **yes: you're using the Muse product
powered by Muse Spark.**

One nuance: Meta doesn't publicly identify the exact Spark version
serving every WhatsApp interaction. The developer API has versioned
model IDs, but that doesn't mean the WhatsApp product necessarily runs
the same version.

Official references mentioned in the original discussion: - Meta
announcement: Muse launch in Germany. - WhatsApp Help: Chat with your
Muse agent.

## 3. Understanding the strengths of Muse Spark

I would divide the capabilities into five categories.

### 1. Reasoning and problem decomposition

Understanding a problem, identifying constraints, evaluating
alternatives, identifying missing information and creating structured
solutions.

**Delegation suitability: Excellent.**

### 2. Planning and specification

Turning vague requirements into structured plans, specifications,
acceptance criteria, implementation steps and technical documentation.

**Delegation suitability: Excellent.**

### 3. Independent review and critique

Challenging architecture, finding conceptual weaknesses, questioning
assumptions, reviewing proposed code and identifying edge cases.

**Delegation suitability: Excellent.**

### 4. Actual implementation

Writing code, changing multiple files, running tests, fixing errors and
working with a real repository.

**Delegation suitability: Use selectively.**

### 5. Research and information synthesis

Comparing technologies, researching libraries, evaluating approaches and
synthesizing large amounts of information.

**Delegation suitability: Excellent.**

An important distinction: Meta's own developer documentation describes
Muse Spark as suitable for agentic and coding work at scale, and Muse
Wonder as its stronger model for complex software engineering and
long-running agentic work. Muse Ember is designed for cheaper,
repetitive subtasks.

That tells us Spark shouldn't be dismissed as a simple chatbot. It is
capable of substantial reasoning. However, the consumer Muse agent in
WhatsApp and a coding agent with direct repository access are two
different things.

## 4. Recommended delegation matrix

This is how I would distribute the work between OpenCode and Muse.

  Task                            Muse Spark           OpenCode
  ------------------------------- -------------------- --------------------------
  Requirements engineering        Primary              Final integration
  Writing technical specs         Primary              Implement
  Creating implementation plans   Primary              Execute
  Architecture alternatives       Primary              Validate against repo
  Brainstorming features          Primary              Implement selected ideas
  Writing documentation           Primary              Check against code
  Reviewing code snippets         Primary              Fix findings
  Reviewing isolated diffs        Primary              Verify findings
  Generating unit tests           Good                 Run and refine
  Writing isolated functions      Good                 Integrate
  Writing complete applications   Limited              Primary
  Debugging runtime errors        Hypotheses           Primary
  Multi-file refactoring          Limited              Primary
  Running tests/builds            Not suitable alone   Primary
  Git operations                  Not suitable alone   Primary

The most important distinction is that Muse should work on *thinking
about the code*, while OpenCode should work on *the actual codebase*.

This is not a statement that Spark cannot write good code. It is about
the economics and capabilities of the workflow.

## 5. The 10 use cases I would actually implement

These are the workflows where the bridge could provide the most value.

### 1. Requirements engineering / specification writer

**My number one recommendation.**

This is probably the best starting point.

**Workflow:**

1.  You tell OpenCode what you want to build.
2.  OpenCode collects the relevant information.
3.  OpenCode sends Muse the feature description and constraints.
4.  Muse creates a detailed technical specification.
5.  OpenCode receives the specification and implements it.

Example request to OpenCode:

> I want to add authentication to my application. We need user
> registration, login, password resets and role-based permissions.

OpenCode delegates to Muse:

> Act as a senior software architect. Turn this request into a complete
> technical specification. Identify missing requirements, security
> considerations, edge cases, API endpoints, data models and acceptance
> criteria. Do not write code.

Muse returns a specification containing:

-   Functional requirements
-   Non-functional requirements
-   API contracts
-   Database schema proposals
-   Authentication and authorization flows
-   Security considerations
-   Edge cases
-   Acceptance criteria
-   Open questions

OpenCode can then use that document as its implementation blueprint.

**Why this is so good:** Muse doesn't need to understand the entire
repository. It needs a well-defined problem and the relevant
constraints.

### 2. Architecture challenger

I particularly like this one because it introduces a second independent
opinion.

OpenCode proposes an architecture. Before implementing it, it sends the
proposal to Muse.

Muse's job is to challenge it.

Example:

> Review this architecture as a principal software architect. Do not
> simply agree with the proposed design. Identify scalability problems,
> unnecessary complexity, security weaknesses, single points of failure
> and alternative approaches. Rank your findings by severity.

Imagine OpenCode proposes:

-   FastAPI backend
-   PostgreSQL
-   Redis
-   Docker
-   Kubernetes
-   REST API

Muse might challenge whether Redis and Kubernetes are actually necessary
for the initial application.

This can save you from overengineering.

### 3. Independent code reviewer

**Very useful.**

This is another excellent delegation target.

OpenCode implements a feature and produces a Git diff.

The bridge sends Muse:

-   The Git diff
-   Relevant source files
-   The original specification
-   The test results, if available

Muse performs a read-only review.

I would specifically instruct it to look for:

1.  Logical errors
2.  Security vulnerabilities
3.  Race conditions
4.  Unhandled exceptions
5.  Missing validation
6.  Performance problems
7.  Violations of the specification
8.  Missing tests

The important thing: Muse should return findings, not rewrite the code.

OpenCode then evaluates the findings and decides what to fix.

This gives you a second model with a different perspective without
paying for another complete coding-agent session.

### 4. Test-case and edge-case generator

This is a fantastic task to outsource.

OpenCode sends Muse a function or specification.

Muse generates:

-   Normal test cases
-   Boundary conditions
-   Invalid inputs
-   Unexpected user behavior
-   Concurrency scenarios
-   Failure scenarios
-   Security-related test cases

For example, for a banking transfer function:

-   What happens when the balance is exactly zero?
-   What happens when two transfers occur simultaneously?
-   What happens if the database connection fails?
-   What happens if the same transaction is submitted twice?
-   What happens if the recipient account is disabled?

Muse returns a test matrix or test code.

OpenCode integrates and executes it.

### 5. Documentation generator

Another very suitable task.

Delegate:

-   README files
-   API documentation
-   Architecture Decision Records (ADRs)
-   Installation guides
-   Configuration documentation
-   Troubleshooting guides
-   Changelogs
-   User manuals

You can even have Muse transform technical implementation details into
understandable documentation.

The advantage is that OpenCode doesn't need to spend expensive reasoning
tokens on writing and polishing prose.

One condition: OpenCode must supply the actual implementation details.
Muse shouldn't invent undocumented functionality.

### 6. Research specialist

Imagine you want to integrate a new technology.

OpenCode asks Muse:

> Research the differences between PostgreSQL, MongoDB and SQLite for
> this particular application. Evaluate operational complexity,
> performance, data consistency, scalability and developer experience.
> Make a recommendation.

Muse produces the research.

OpenCode gets the result and makes the final technical decision.

Other examples:

-   Compare Python frameworks.
-   Evaluate authentication libraries.
-   Compare message brokers.
-   Investigate an unfamiliar protocol.
-   Research security best practices.
-   Compare cloud architectures.

For current information, make sure the task gives Muse access to
reliable documentation or browsing. Model knowledge alone isn't
sufficient for version-sensitive decisions.

### 7. Refactoring recommendations

OpenCode identifies a complicated piece of code and sends it to Muse.

Muse should not rewrite it immediately.

Instead, ask:

> Analyze this code for maintainability. Identify code smells, excessive
> coupling, duplicated logic and possible abstractions. Propose a
> refactoring strategy without changing behavior.

OpenCode then implements the recommended changes.

This separation is valuable because the reviewer doesn't become attached
to its own implementation.

### 8. Product owner / feature ideation

This is a slightly different use case.

Muse acts as a product manager.

You describe the application and its purpose. Muse generates:

-   Feature ideas
-   User stories
-   Product improvements
-   UX suggestions
-   Prioritization
-   MVP scope
-   Future roadmap

For example:

> Look at this application concept and identify ten features that would
> significantly improve its usefulness. Rank them by user value,
> implementation complexity and expected maintenance cost.

You then decide which features OpenCode should implement.

### 9. Error analysis and debugging hypotheses

This is useful, but I wouldn't outsource the actual debugging loop.

OpenCode sends Muse:

-   Error message
-   Stack trace
-   Relevant code
-   Recent changes
-   Environment information

Muse returns:

-   Possible root causes
-   Ranked hypotheses
-   Diagnostic commands
-   Suggested fixes
-   Potential side effects

OpenCode executes the diagnostics and validates the fix.

The distinction matters: Muse can reason about a stack trace, but
OpenCode can actually run the application and establish what happened.

### 10. Specification compliance audit

This is a particularly interesting one.

Remember the specification from use case 1?

After implementation, OpenCode sends Muse:

-   Original specification
-   Current implementation summary
-   Git diff
-   Test results

Muse checks whether the implementation actually satisfies the
requirements.

It produces a compliance matrix:

  Requirement         Status    Explanation
  ------------------- --------- --------------------------
  User registration   Pass      Implemented
  Password reset      Pass      Implemented
  Role permissions    Partial   Admin role missing
  Input validation    Fail      Missing email validation
  Rate limiting       Fail      Not implemented

OpenCode then fixes the missing pieces.

This creates a nice closed-loop workflow:

1.  **Muse:** Create specification.
2.  **OpenCode:** Implement.
3.  **Muse:** Independently review.
4.  **OpenCode:** Fix and test.
5.  **Muse:** Final compliance audit.

## 6. Give Muse different specialist roles

I wouldn't just have one generic Muse prompt.

I'd create a collection of predefined roles. OpenCode decides which role
to invoke based on the task.

  -----------------------------------------------------------------------
  Role                                Responsibility
  ----------------------------------- -----------------------------------
  Spec Architect                      Requirements, technical
                                      specifications, acceptance criteria

  Principal Architect                 Architecture reviews, scalability
                                      and design decisions

  Code Reviewer                       Read-only review of diffs, bugs and
                                      security concerns

  QA Engineer                         Test cases, edge cases and test
                                      strategies

  Technical Writer                    Documentation, READMEs and ADRs

  Research Analyst                    Technology comparisons and external
                                      research

  Product Manager                     Feature ideas, user stories and
                                      roadmaps

  Security Analyst                    Threat modelling, security reviews
                                      and risk analysis
  -----------------------------------------------------------------------

Each role gets its own system prompt, output format and quality
requirements.

For example, the Code Reviewer should always return:

-   Finding ID
-   Severity
-   File and line
-   Description
-   Why it matters
-   Suggested fix
-   Confidence

This makes the bridge much easier to orchestrate because OpenCode
receives predictable outputs rather than unstructured conversations.

## 7. How I would distribute the actual work

I'd use a simple routing strategy.

### OpenCode = Main orchestrator

Owns the repository, execution, implementation, testing and final
decisions.

### Muse Spark = Reasoning specialist

-   Complex specifications
-   Architecture critique
-   Independent reviews
-   Research and planning
-   Edge-case analysis

### DeepSeek = Coding worker

-   Main coding work (depending on which DeepSeek model you have)
-   Code generation
-   Debugging and implementation

### Your other OpenCode models

-   Fast, repetitive work
-   Lightweight code changes
-   Summarization
-   Local tasks, depending on their capabilities

One important detail: Muse should not automatically receive the entire
repository every time.

OpenCode should prepare a compact task package containing only the
relevant information.

For example, a code review might need 5,000--10,000 tokens of relevant
context rather than 100,000 tokens of repository history.

This is important because you don't want to replace OpenCode token
consumption with unnecessary Muse usage.

## 8. The most interesting idea: a two-model development lifecycle

The strongest workflow combines the specialist roles into a repeatable
process:

``` text
Muse: Create specification
          |
          v
OpenCode: Implement
          |
          v
Muse: Independently review
          |
          v
OpenCode: Fix and test
          |
          v
Muse: Final compliance audit
```

This separates independent analysis from implementation and
verification.

## 9. An important technical limitation of the bridge

There are actually two different integration possibilities.

### A. Calling the Muse agent in WhatsApp

OpenCode sends a task to your personal Muse agent, and Muse returns the
result.

**Limitation:** No documented public agent API was verified for
programmatically sending requests to your personal Muse agent and
retrieving its responses. WhatsApp messaging automation could
potentially approximate this, but I wouldn't build a production
architecture around unofficial UI automation.

### B. Calling Muse Spark through Meta's Model API

OpenCode sends a request directly to Muse Spark using Meta's developer
API.

**This is the official developer route.**

This gives you a proper model endpoint, independent of WhatsApp. You can
use it as another model in your OpenCode architecture.

See the [Meta Model API documentation](https://developers.meta.com/).

There is also an interesting route in the opposite direction: Muse
supports connectors, including custom integrations. You could expose
selected OpenCode functionality through a secured MCP-compatible service
and let Muse call it.

That means your architecture could look like this:

``` text
WhatsApp / Personal Muse
Your mobile interface
          |
          v
Custom connector / secure API
          |
          v
OpenCode
Central orchestrator and execution engine
          |
          +--------------------+
          |                    |
          v                    v
Muse Spark API          DeepSeek / other models
Reasoning               Coding
```

The important distinction: the direct Model API gives you Muse Spark's
model intelligence, not the personal Muse agent's persistent memory,
connected apps, cloud computer and agent workflows.

## 10. How to save OpenCode tokens intelligently

I would implement a delegation policy rather than simply asking OpenCode
to delegate whenever it feels like it.

  -----------------------------------------------------------------------
  Situation                           Routing
  ----------------------------------- -----------------------------------
  Need to think through a new feature Muse

  Need a technical specification      Muse

  Need a second opinion               Muse

  Need a code review                  Muse

  Need test ideas                     Muse

  Need to write actual repository     OpenCode
  files                               

  Need to execute commands            OpenCode

  Need to fix failing tests           OpenCode

  Need to debug with runtime access   OpenCode

  Need to make a small isolated code  Whichever model is cheapest and
  snippet                             sufficiently capable
  -----------------------------------------------------------------------

### A very important optimization

Don't send Muse everything.

Use a three-stage process:

1.  OpenCode prepares a compact context package.
2.  Muse performs its specialist task and returns a structured result.
3.  OpenCode uses that result without repeatedly forwarding the entire
    conversation.

Also, avoid unnecessary back-and-forth between models. One well-defined
delegation request with a structured response is generally better than
five rounds of discussion.

### Suggested delegation prompt

This is the generic instruction I would give OpenCode:

``` text
# Muse Delegation Policy

You have access to an external AI specialist called Meta Muse Spark.

Your objective is to reduce consumption of the primary OpenCode coding model while maintaining or improving output quality.

## Delegate to Muse when:
- Creating technical specifications.
- Developing implementation plans.
- Evaluating architecture alternatives.
- Conducting independent code reviews.
- Generating test cases and edge cases.
- Writing technical documentation.
- Researching technologies and libraries.
- Challenging assumptions and identifying risks.
- Performing specification compliance reviews.

## Keep tasks in OpenCode when:
- Reading or modifying repository files.
- Running terminal commands.
- Executing tests or builds.
- Debugging issues requiring runtime access.
- Implementing multi-file changes.
- Performing Git operations.

## Delegation requirements:
1. Define a specific task and expected output.
2. Provide only the context necessary for the task.
3. Assign an appropriate specialist role to Muse.
4. Require structured, actionable results.
5. Ask Muse to identify assumptions and uncertainties.
6. Never blindly accept Muse's recommendations.
7. Validate recommendations against the actual repository.
8. Do not delegate tasks that require access to tools or files Muse cannot access.

## Optimization objective:
Use Muse for independent reasoning and analytical work wherever this reduces expensive OpenCode model usage without compromising implementation quality.

OpenCode remains responsible for all final implementation decisions.
```

## 11. What I would build first

I wouldn't implement all eight specialist agents immediately.

I'd start with these four:

### 1. Specification Writer

**Highest priority.** Use before implementation.

### 2. Independent Code Reviewer

Use after implementation.

### 3. Architecture Challenger

Use before architectural decisions.

### 4. QA / Test Generator

Use before and after implementation.

You can configure separate specialist agents in OpenCode using its
[custom agent and subagent
functionality](https://opencode.ai/docs/agents/). The agents can have
separate system prompts, models and permissions.

One final consideration: your code may contain proprietary information,
credentials or sensitive configuration. Don't automatically send entire
repositories or `.env` files to an external consumer agent. Use explicit
allowlists and redact secrets. Also, don't assume that using the free
WhatsApp interface means unlimited or contractually equivalent API
usage.

## 12. Three things to establish before designing the final architecture

The optimal delegation strategy depends on your actual models and how
you want the bridge to work.

### 1. Which three models are currently available in your OpenCode setup?

For example: DeepSeek + Qwen3 14B + another model.

### 2. How do you envision the bridge?

-   Both directions
-   OpenCode → Muse only
-   WhatsApp/Muse → OpenCode only
-   Direct Meta Model API for Spark, plus WhatsApp as a separate
    interface

### 3. What's your primary objective?

-   Minimize paid tokens while maximizing quality
-   Maximize output quality using multiple AI models
-   Build an autonomous multi-agent development system
-   A combination of all three

## 13. Overall recommendation

**Build OpenCode as your central brain, Muse as your independent
reasoning and review specialist, and your other models as implementation
workers.**

That way, you aren't just connecting two AI assistants. You're creating
a multi-model development system in which each model has a defined job
and earns its place in the workflow.
