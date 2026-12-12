;; Python AST Query
(function_definition
  name: (identifier) @name) @definition.function

(class_definition
  name: (identifier) @name) @definition.class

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
    name: (dotted_name) @import.source
    alias: (identifier) @import.alias)) @import

(import_from_statement
  module_name: [(dotted_name) (relative_import)] @import.source) @import

(import_from_statement
  name: (dotted_name (identifier) @import.binding))

(import_from_statement
  name: (aliased_import
    name: (dotted_name (identifier) @import.binding)
    alias: (identifier) @import.alias))

;; Module-level top-level variable / constant assignments (e.g. PromptTemplate declarations)
(module
  (expression_statement
    (assignment
      left: (identifier) @name)) @definition.variable)
