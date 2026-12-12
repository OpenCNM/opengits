;; TSX AST Query
(function_declaration
  name: (identifier) @name) @definition.function

(variable_declarator
  name: (identifier) @name
  value: [(arrow_function) (function_expression)]) @definition.function

(export_statement
  declaration: (lexical_declaration
    (variable_declarator
      name: (identifier) @name) @definition.variable))

(export_statement
  declaration: (variable_declaration
    (variable_declarator
      name: (identifier) @name) @definition.variable))

(method_definition
  name: (property_identifier) @name) @definition.method

(class_declaration
  name: (type_identifier) @name) @definition.class

(interface_declaration
  name: (type_identifier) @name) @definition.interface

(type_alias_declaration
  name: (type_identifier) @name) @definition.type

(enum_declaration
  name: (identifier) @name) @definition.type

(call_expression
  function: (identifier) @name) @reference.call

(call_expression
  function: (member_expression
    object: (_) @call.operand
    property: (property_identifier) @name)) @reference.call

(import_statement
  source: (string) @import.source) @import

(export_statement
  source: (string) @import.source) @import

(export_statement
  (export_clause
    (export_specifier
      name: (identifier) @import.binding
      alias: (identifier)? @import.alias))
  source: (string))

(call_expression
  function: (import)
  arguments: (arguments (string) @import.source)) @import

(import_specifier
  name: (identifier) @import.binding
  alias: (identifier)? @import.alias)

(namespace_import
  (identifier) @import.binding)

(import_clause
  (identifier) @import.binding)
