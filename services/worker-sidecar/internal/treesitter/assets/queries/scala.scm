;; Scala AST Query
(function_definition
  name: (identifier) @name) @definition.function

(class_definition
  name: (identifier) @name) @definition.class

(object_definition
  name: (identifier) @name) @definition.class

(trait_definition
  name: (identifier) @name) @definition.interface

(call_expression
  function: (identifier) @name) @reference.call

(call_expression
  function: (field_expression
    value: (_) @call.operand
    field: (identifier) @name)) @reference.call

((import_declaration
  path: (stable_identifier
    _
    (identifier) @import.binding) @import.source) @import
 (#not-match? @import "\\._$")
 (#not-match? @import "\\{"))

((import_declaration
  path: (identifier) @import.source @import.binding) @import
 (#not-match? @import "\\._$")
 (#not-match? @import "\\{"))

(import_declaration
  path: (_) @import.source
  (wildcard) @import.dot) @import

(import_declaration
  path: (_) @import.source
  (import_selectors
    [
      (identifier) @import.binding
      (renamed_identifier
        name: (identifier) @import.binding
        alias: (identifier) @import.alias)
    ])) @import
