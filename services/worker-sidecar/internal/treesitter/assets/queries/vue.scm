;; Vue SFC AST Query: capture <script> blocks and lang attribute for JS/TS sub-parsing.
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
