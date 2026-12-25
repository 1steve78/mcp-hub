# MCP Hub Gateway Architecture

MCP Hub acts as a unified **MCP Gateway** between the LLM Agent Engine (Ollama) and multiple external MCP servers. Instead of coupling the agent to individual tool providers, the gateway presents a single, policy-enforced tool ecosystem.

```text
+-------------------------------------------------------+
|                Ollama + Agent Engine                  |
|         (Sees one unified collection of tools)        |
+---------------------------+---------------------------+
                            |
                            v
+-------------------------------------------------------+
|                   MCP Hub Gateway                     |
|  • Service Discovery   • Namespace Routing Table      |
|  • Lifecycle & Health  • Central Policy & Telemetry   |
+--------+------------------+------------------+--------+
         |                  |                  |
         v                  v                  v
  [Filesystem MCP]    [GitHub MCP]       [SQLite MCP]