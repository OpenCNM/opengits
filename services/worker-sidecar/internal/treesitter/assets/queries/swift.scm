;; Swift AST Query
(function_declaration
  name: (simple_identifier) @name) @definition.function

(class_declaration
  name: (type_identifier) @name) @definition.class

(protocol_declaration
  name: (type_identifier) @name) @definition.interface

(call_expression
  (simple_identifier) @name) @reference.call

(call_expression
  (navigation_expression
    target: (_) @call.operand
    suffix: (navigation_suffix
      suffix: (simple_identifier) @name))) @reference.call

(import_declaration
  (identifier
    (simple_identifier) @import.binding .) @import.source) @import
