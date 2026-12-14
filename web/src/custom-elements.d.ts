// SPDX-License-Identifier: Apache-2.0
// Ambient declarations for @voidable/ui 0.13.1 custom elements used as JSX tags.
import type { JSX } from 'solid-js';

type VoidColor = 'default' | 'error' | 'warning' | 'caution' | 'success' | 'info' | 'notice' | 'highlight';

type VoidBannerProps = JSX.HTMLAttributes<HTMLElement> & {
  color?: VoidColor;
  variant?: 'subtle' | 'filled';
};

type VoidButtonProps = JSX.HTMLAttributes<HTMLElement> & {
  variant?: 'outline' | 'filled' | 'ghost';
  color?: VoidColor;
  disabled?: boolean;
  size?: 'sm' | 'md' | 'lg';
  type?: 'button' | 'submit' | 'reset';
};

type VoidInputProps = JSX.HTMLAttributes<HTMLElement> & {
  placeholder?: string;
  value?: string;
  type?: string;
  disabled?: boolean;
  required?: boolean;
  name?: string;
};

type VoidSelectProps = JSX.HTMLAttributes<HTMLElement> & {
  value?: string;
  size?: 'sm' | 'md' | 'lg';
};

type VoidDialogProps = JSX.HTMLAttributes<HTMLElement> & {
  open?: boolean;
  size?: 'sm' | 'md' | 'lg';
  'aria-label'?: string;
  'hide-close'?: boolean;
};

type VoidSkeletonProps = JSX.HTMLAttributes<HTMLElement> & {
  shape?: 'text' | 'circular' | 'rectangular';
};

type VoidBadgeProps = JSX.HTMLAttributes<HTMLElement> & {
  color?: VoidColor;
  variant?: 'filled' | 'outline';
  size?: 'sm' | 'md' | 'lg';
};

type VoidStackProps = JSX.HTMLAttributes<HTMLElement> & {
  gap?: 'tight' | 'inside' | 'stack' | 'group' | 'section';
};

type VoidEmptyProps = JSX.HTMLAttributes<HTMLElement> & {
  bordered?: boolean;
  size?: 'sm' | 'md';
};

type VoidTableProps = JSX.HTMLAttributes<HTMLElement> & {
  striped?: boolean;
  hoverable?: boolean;
  compact?: boolean;
  bordered?: boolean;
  inset?: boolean;
  stack?: boolean;
  scrollable?: boolean;
  'sticky-header'?: boolean;
  'sticky-column'?: boolean;
};

type VoidFieldProps = JSX.HTMLAttributes<HTMLElement> & {
  label?: string;
  helper?: string;
  error?: string;
  required?: boolean;
};

declare module 'solid-js' {
  namespace JSX {
    interface IntrinsicElements {
      'void-banner': VoidBannerProps;
      'void-banner-title': JSX.HTMLAttributes<HTMLElement>;
      'void-banner-description': JSX.HTMLAttributes<HTMLElement>;
      'void-banner-actions': JSX.HTMLAttributes<HTMLElement>;
      'void-button': VoidButtonProps;
      'void-input': VoidInputProps;
      'void-select': VoidSelectProps;
      'void-field': VoidFieldProps;
      'void-dialog': VoidDialogProps;
      'void-dialog-title': JSX.HTMLAttributes<HTMLElement>;
      'void-dialog-description': JSX.HTMLAttributes<HTMLElement>;
      'void-dialog-body': JSX.HTMLAttributes<HTMLElement>;
      'void-dialog-actions': JSX.HTMLAttributes<HTMLElement>;
      'void-skeleton': VoidSkeletonProps;
      'void-badge': VoidBadgeProps;
      'void-rows': JSX.HTMLAttributes<HTMLElement>;
      'void-row': JSX.HTMLAttributes<HTMLElement>;
      'void-row-text': JSX.HTMLAttributes<HTMLElement>;
      'void-stack': VoidStackProps;
      'void-actions': JSX.HTMLAttributes<HTMLElement>;
      'void-empty': VoidEmptyProps;
      'void-toolbar': JSX.HTMLAttributes<HTMLElement>;
      'void-table': VoidTableProps;
    }
  }
}
