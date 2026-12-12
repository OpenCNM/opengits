;; Ruby AST Query
(method
  name: (identifier) @name) @definition.method

(singleton_method
  name: (identifier) @name) @definition.method

(class
  name: [(constant) (scope_resolution)] @name) @definition.class

(module
  name: [(constant) (scope_resolution)] @name) @definition.class

(call
  receiver: (_) @call.operand
  method: (identifier) @name) @reference.call

((call
  !receiver
  method: (identifier) @name) @reference.call
 (#not-match? @name "^(require|require_relative|load)$"))

((call
  !receiver
  method: (identifier) @_req
  arguments: (argument_list
    (string (string_content) @import.source))) @import
 (#match? @_req "^(require|require_relative|load)$"))
