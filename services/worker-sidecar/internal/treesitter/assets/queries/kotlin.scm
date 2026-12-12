;; Kotlin AST Query
(function_declaration
  (simple_identifier) @name) @definition.function

(class_declaration
  (type_identifier) @name) @definition.class

(object_declaration
  (type_identifier) @name) @definition.class

(call_expression
  (simple_identifier) @name) @reference.call

(call_expression
  (navigation_expression
    (_) @call.operand
    (navigation_suffix
      (simple_identifier) @name))) @reference.call

((import_header
  (identifier
    (simple_identifier) @import.binding .) @import.source) @import
 (#not-match? @import "\\.\\*")
 (#not-match? @import "\\s+as\\s+"))

(import_header
  (identifier
    (simple_identifier) @import.binding .) @import.source
  (import_alias
    (type_identifier) @import.alias)) @import

(import_header
  (identifier) @import.source
  (wildcard_import) @import.dot) @import
