;; Zig AST Query
(function_declaration
  name: (identifier) @name) @definition.function

(variable_declaration
  (identifier) @name
  [
    (struct_declaration)
    (enum_declaration)
    (union_declaration)
  ]) @definition.type

(call_expression
  function: (identifier) @name) @reference.call

(call_expression
  function: (field_expression
    object: (_) @call.operand
    member: (identifier) @name)) @reference.call

((variable_declaration
  (identifier) @import.binding
  (builtin_function
    (builtin_identifier) @_bi
    (arguments (string (string_content) @import.source)))) @import
 (#eq? @_bi "@import"))

((builtin_function
  (builtin_identifier) @_bi
  (arguments (string (string_content) @import.source))) @import
 (#eq? @_bi "@import"))
