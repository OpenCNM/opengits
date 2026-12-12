;; C# AST Query
(method_declaration
  name: (identifier) @name) @definition.method

(local_function_statement
  name: (identifier) @name) @definition.function

(constructor_declaration
  name: (identifier) @name) @definition.method

(class_declaration
  name: (identifier) @name) @definition.class

(interface_declaration
  name: (identifier) @name) @definition.interface

(struct_declaration
  name: (identifier) @name) @definition.class

(record_declaration
  name: (identifier) @name) @definition.class

(enum_declaration
  name: (identifier) @name) @definition.type

(invocation_expression
  function: (identifier) @name) @reference.call

(invocation_expression
  function: (member_access_expression
    expression: (_) @call.operand
    name: (identifier) @name)) @reference.call

((using_directive
  (identifier) @import.source @import.binding) @import
 (#not-match? @import "="))

((using_directive
  (qualified_name
    _
    (identifier) @import.binding) @import.source) @import
 (#not-match? @import "="))

(using_directive
  (name_equals (identifier) @import.alias)
  (identifier) @import.source @import.binding) @import

(using_directive
  (name_equals (identifier) @import.alias)
  (qualified_name
    _
    (identifier) @import.binding) @import.source) @import
