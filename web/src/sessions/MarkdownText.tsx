import { memo } from 'react';

import { Text } from '../components/Text/Text';
import { parseMarkdown } from './markdown';

/* The paragraphs of one piece of Kaddie's text, as elements. No HTML is read from the text,
   and Text shows invisible and direction-changing characters as escapes. */
export const MarkdownText = memo(function MarkdownText({ source }: { source: string }) {
  return (
    <>
      {parseMarkdown(source).map((paragraph, i) => (
        <p key={i}>
          {paragraph.map((part, j) =>
            part.kind === 'code' ? (
              <code key={j}>
                <Text value={part.text} />
              </code>
            ) : (
              <Text key={j} value={part.text} />
            ),
          )}
        </p>
      ))}
    </>
  );
});
