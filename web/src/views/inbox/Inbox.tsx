import { useEffect } from 'react';

export function Inbox() {
  useEffect(() => {
    document.title = 'Inbox · Kaddie';
  }, []);
  return (
    <div className="view">
      <h1>Inbox</h1>
    </div>
  );
}
