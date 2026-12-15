;; Lua AST Query
(function_definition_statement
  name: [
    (identifier) @name
    (variable field: (identifier) @name)
    (variable method: (identifier) @name)
  ]) @definition.function

(local_function_definition_statement
  name: (identifier) @name) @definition.function

((call
  function: (variable name: (identifier) @name)) @reference.call
 (#not-eq? @name "require"))

(call
  function: (variable
    table: (_) @call.operand
    method: (identifier) @name)) @reference.call

(call
  function: (variable
    table: (_) @call.operand
    field: (identifier) @name)) @reference.call

((local_variable_declaration
  (variable_list
    (variable name: (identifier) @import.binding))
  (expression_list
    value: (call
      function: (variable name: (identifier) @_req)
      arguments: (argument_list
        [
          (string) @import.source
          (expression_list (string) @import.source)
        ])))) @import
 (#eq? @_req "require"))

((call
  function: (variable name: (identifier) @_req)
  arguments: (argument_list
    [
      (string) @import.source
      (expression_list (string) @import.source)
    ])) @import
 (#eq? @_req "require"))
