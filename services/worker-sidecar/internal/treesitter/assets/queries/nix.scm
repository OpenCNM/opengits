;; Nix AST Query
(binding
  attrpath: (attrpath
    attr: (identifier) @name)
  expression: (function_expression)) @definition.function

(binding
  attrpath: (attrpath
    attr: (identifier) @name)
  expression: (attrset_expression)) @definition.variable

(binding
  attrpath: (attrpath
    attr: (identifier) @name)
  expression: (rec_attrset_expression)) @definition.variable
