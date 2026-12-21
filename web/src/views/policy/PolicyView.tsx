import { useEffect } from 'react';

export function PolicyView() {
  useEffect(() => {
    document.title = 'Policy viewer · Kaddie';
  }, []);
  return (
    <div className="view">
      <h1>Policy viewer</h1>
    </div>
  );
}
