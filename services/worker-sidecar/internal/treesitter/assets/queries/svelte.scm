;; Svelte SFC AST Query: capture <script> blocks, lang attribute, and template expressions for JS/TS sub-parsing.
(script_element
  (start_tag)
  (raw_text) @script.body) @script.block

((script_element
  (start_tag
    (attribute
      (attribute_name) @_attr
      [
        (quoted_attribute_value (attribute_value) @script.lang)
        (attribute_value) @script.lang
      ]))) @script.block
 (#eq? @_attr "lang"))

(expression
  (raw_text_expr) @script.expr)
