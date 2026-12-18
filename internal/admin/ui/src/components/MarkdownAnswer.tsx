/**
 * Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
 * SPDX-License-Identifier: agpl
 */

import Markdown from "react-markdown";
import remarkGfm from "remark-gfm";

export function MarkdownAnswer({ answer }: { readonly answer: string }) {
  return (
    <div className="ask-jul-markdown">
      <Markdown
        remarkPlugins={[remarkGfm]}
        skipHtml
        components={{
          a: ({ href, children }) =>
            href ? (
              <a href={href} target="_blank" rel="noopener noreferrer">
                {children}
              </a>
            ) : (
              <span>{children}</span>
            ),
          img: ({ alt }) => (
            <span className="text-jul-muted">
              {alt ? `[image omitted: ${alt}]` : "[image omitted]"}
            </span>
          ),
        }}
      >
        {answer}
      </Markdown>
    </div>
  );
}
