import { useEffect } from 'react';

export function PolicySimulator() {
  useEffect(() => {
    document.title = 'Policy simulator · Kaddie';
  }, []);
  return (
    <div className="view">
      <h1>Policy simulator</h1>
    </div>
  );
}
