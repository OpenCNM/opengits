;; Protocol Buffers (Proto) AST Query
(message
  (message_name (identifier) @name)) @definition.type

(enum
  (enum_name (identifier) @name)) @definition.type

(service
  (service_name (identifier) @name)) @definition.class

(rpc
  (rpc_name (identifier) @name)) @definition.function

(import
  path: (string) @import.source) @import
