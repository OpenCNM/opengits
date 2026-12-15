;; Mojo AST Query
(function_definition
  name: (identifier) @name) @definition.function

(class_definition
  name: (identifier) @name) @definition.class

(trait_definition
  name: (identifier) @name) @definition.type

(enum_definition
  name: (identifier) @name) @definition.type

(extension_definition
  name: (identifier) @name) @definition.class

(parameterized_alias_statement
  name: (identifier) @name) @definition.variable

(call
  function: (identifier) @name) @reference.call

(call
  function: (attribute
    object: (_) @call.operand
    attribute: (identifier) @name)) @reference.call

(import_statement
  name: (dotted_name) @import.source) @import

(import_statement
  name: (aliased_import
    name: (dotted_name) @import.source)) @import

(import_from_statement
  module_name: [(dotted_name) (relative_import)] @import.source) @import
